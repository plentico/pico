package pico

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

func parseNoFix(input string) ([]*html.Node, error) {
	var nodes []*html.Node
	z := html.NewTokenizer(strings.NewReader(input))

	var stack []*html.Node
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			err := z.Err()
			if err == io.EOF {
				return nodes, nil
			}
			return nil, err

		case html.StartTagToken, html.SelfClosingTagToken:
			token := z.Token()
			node := &html.Node{
				Type:     html.ElementNode,
				DataAtom: token.DataAtom,
				Data:     token.Data,
				Attr:     token.Attr,
			}

			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				if parent.LastChild == nil {
					parent.FirstChild = node
				} else {
					parent.LastChild.NextSibling = node
				}
				node.PrevSibling = parent.LastChild
				parent.LastChild = node
				node.Parent = parent
			} else {
				nodes = append(nodes, node)
			}

			if token.Type != html.SelfClosingTagToken && !isVoidElement(token.DataAtom) {
				stack = append(stack, node)
			}

		case html.EndTagToken:
			token := z.Token()
			if len(stack) == 0 {
				continue
			}
			if stack[len(stack)-1].Data == token.Data {
				stack = stack[:len(stack)-1]
			}

		case html.TextToken:
			token := z.Token()
			node := &html.Node{
				Type: html.TextNode,
				Data: string(token.Data),
			}
			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				if parent.LastChild == nil {
					parent.FirstChild = node
				} else {
					parent.LastChild.NextSibling = node
				}
				node.PrevSibling = parent.LastChild
				parent.LastChild = node
				node.Parent = parent
			} else {
				nodes = append(nodes, node)
			}

		case html.CommentToken:
			token := z.Token()
			node := &html.Node{
				Type: html.CommentNode,
				Data: string(token.Data),
			}
			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				if parent.LastChild == nil {
					parent.FirstChild = node
				} else {
					parent.LastChild.NextSibling = node
				}
				node.PrevSibling = parent.LastChild
				parent.LastChild = node
				node.Parent = parent
			} else {
				nodes = append(nodes, node)
			}

		case html.DoctypeToken:
			token := z.Token()
			node := &html.Node{
				Type: html.DoctypeNode,
				Data: string(token.Data),
			}
			nodes = append(nodes, node)
		}
	}
}

func isVoidElement(a atom.Atom) bool {
	switch a {
	case atom.Area, atom.Base, atom.Br, atom.Col, atom.Command,
		atom.Embed, atom.Hr, atom.Img, atom.Input, atom.Keygen,
		atom.Link, atom.Meta, atom.Param, atom.Source, atom.Track, atom.Wbr:
		return true
	default:
		return false
	}
}

// extractPClassNames parses a p-class ternary expression and extracts class names
// Format: condition ? 'trueClass' : 'falseClass'
// Only extracts classes from the true/false branches (after the ?)
func extractPClassNames(pClassVal string) []string {
	var classes []string

	// Find the position of ? to skip the condition part
	qIdx := strings.Index(pClassVal, "?")
	if qIdx == -1 {
		return classes
	}

	// Only look at the part after ?
	tBranchPart := pClassVal[qIdx+1:]

	// Regex to match quoted strings in the true/false branches
	re := regexp.MustCompile(`'([^']*)'`)
	matches := re.FindAllStringSubmatch(tBranchPart, -1)
	for _, match := range matches {
		if len(match) > 1 && match[1] != "" {
			// Split by space in case multiple classes are in one string
			for _, class := range strings.Fields(match[1]) {
				if class != "" {
					classes = append(classes, class)
				}
			}
		}
	}
	return classes
}

// scopeSeed, when provided, makes scoped class generation deterministic
// (derived from scopeSeed[0] + tag) instead of random. Dynamic components use
// their registry name as the seed so inline SSR markup and the p-comp-src
// client registry source share scoped classes.
func scopeHTML(markup string, props CompProps, pScopeExp string, fence string, usePattr bool, scopeSeed ...string) (string, []scopedElement) {
	scopedElements := []scopedElement{}
	var markupBuilder strings.Builder

	nodes, err := parseNoFix(markup)
	if err != nil {
		return markup, scopedElements
	}

	// Combine regular and sync props for root data JSON (used in CMS forms, etc.)
	allProps := make(map[string]any)
	externalProps := make(map[string]string)
	for k, v := range props.Regular {
		if external, ok := v.(ExternalProp); ok {
			externalProps[k] = external.Source
			continue
		}
		allProps[k] = v
	}
	for k, v := range props.Sync {
		allProps[k] = v
	}

	for _, node := range nodes {
		if node.Type == html.ElementNode && node.Data == "html" {
			for c := node.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == html.ElementNode && c.Data == "head" {
					if len(allProps) > 0 || len(externalProps) > 0 {
						rootData, _ := json.Marshal(allProps)
						rootDataScript := &html.Node{
							Type: html.ElementNode,
							Data: "script",
							Attr: []html.Attribute{
								{Key: "id", Val: "p-root-data"},
								{Key: "type", Val: "application/json"},
							},
						}
						if len(externalProps) > 0 {
							sources, _ := json.Marshal(externalProps)
							rootDataScript.Attr = append(rootDataScript.Attr, html.Attribute{Key: "p-external-props", Val: string(sources)})
						}
						rootDataScript.AppendChild(&html.Node{
							Type: html.TextNode,
							Data: string(rootData),
						})

						if c.FirstChild != nil {
							c.InsertBefore(rootDataScript, c.FirstChild)
						} else {
							c.AppendChild(rootDataScript)
						}
					}
				}
			}
		}

		if usePattr && node.Type == html.ElementNode && ((len(props.Regular) > 0 || len(props.Sync) > 0 || len(props.Spread) > 0) || pScopeExp != "") {
			if node.Data != "html" {
				// Spread objects first, then explicit props, then local defaults.
				regularScope := flattenCompArgs(props.Regular, props.Spread)
				// Add sync props to p-scope:sync
				syncScope := flattenCompArgs(props.Sync)

				if regularScope != "" {
					// Prop initializers must run even when the component's first
					// statement happens to be the same assignment expression.
					pScopeExp = regularScope + pScopeExp
				}

				// Add p-scope attribute
				if pScopeExp != "" {
					node.Attr = append(node.Attr, html.Attribute{Key: "p-scope", Val: pScopeExp})
				}

				// Add p-scope:sync attribute if there are sync props
				if syncScope != "" {
					node.Attr = append(node.Attr, html.Attribute{Key: "p-scope:sync", Val: syncScope})
				}
			} else {
				// For html tag, only add regular p-scope
				if pScopeExp != "" {
					node.Attr = append(node.Attr, html.Attribute{Key: "p-scope", Val: pScopeExp})
				}
			}
		}

		node, scopedElements = traverse(node, scopedElements, fence, usePattr, scopeSeed...)

		if err := html.Render(&markupBuilder, node); err != nil {
			log.Fatal(err)
		}
	}

	return markupBuilder.String(), scopedElements
}

func evalExpressionModifiers(expression string, fence string) (string, bool) {
	parsed := ParseExpression(expression)
	evaluated := fmt.Sprintf("%v", evalJS(parsed.Base, fence))
	isHTML := false
	var allowedTags []string
	for _, mod := range parsed.Modifiers {
		if mod.Name == "html" {
			isHTML = true
			allowedTags = mod.Args
			break
		}
		if mod.Name == "trim" && len(mod.Args) > 0 {
			if maxLen, err := strconv.Atoi(mod.Args[0]); err == nil {
				evaluated = trimHTML(evaluated, maxLen)
			}
		}
	}
	if isHTML && len(allowedTags) > 0 {
		evaluated = sanitizeHTML(evaluated, allowedTags)
	}
	return evaluated, isHTML
}

func traverse(node *html.Node, scopedElements []scopedElement, fence string, usePattr bool, scopeSeed ...string) (*html.Node, []scopedElement) {
	var traverseFunc func(*html.Node)
	traverseFunc = func(node *html.Node) {
		if node.Type == html.TextNode {
			if strings.Contains(node.Data, "{") && strings.Contains(node.Data, "}") {
				if p := node.Parent; p != nil && p.Data == "script" {
					for _, attr := range p.Attr {
						if attr.Key == "type" && attr.Val == "application/json" {
							return
						}
					}
				}
				if usePattr || strings.Contains(node.Data, "|") {
					// Modifiers affect SSR even when Pattr hydration is disabled.
					// Check if this is a simple expression or one with modifiers
					expr := node.Data
					// Extract the expression between braces
					startIdx := strings.Index(expr, "{")
					endIdx := strings.LastIndex(expr, "}")
					if startIdx != -1 && endIdx != -1 && endIdx > startIdx {
						innerExpr := expr[startIdx : endIdx+1]
						// Check if expression contains pipe (modifier syntax)
						if strings.Contains(innerExpr, "|") {
							// Process with modifiers
							if usePattr {
								attrKey, attrValue := ProcessExpression(innerExpr)
								attr := html.Attribute{
									Key: attrKey,
									Val: attrValue,
								}
								node.Parent.Attr = append(node.Parent.Attr, attr)
							}
							// Evaluate for SSR
							evaluated, isHTML := evalExpressionModifiers(innerExpr[1:len(innerExpr)-1], fence)
							if isHTML {
								// Parse evaluated HTML and insert as nodes
								htmlNodes, err := parseNoFix(evaluated)
								if err == nil && len(htmlNodes) > 0 {
									// Keep the original text node as an anchor so every fragment is
									// inserted before the same following sibling in source order.
									node.Data = expr[:startIdx]
									nextSibling := node.NextSibling
									for _, n := range htmlNodes {
										node.Parent.InsertBefore(n, nextSibling)
									}
									if afterText := expr[endIdx+1:]; afterText != "" {
										node.Parent.InsertBefore(&html.Node{
											Type: html.TextNode,
											Data: afterText,
										}, nextSibling)
									}
								} else {
									// Fallback: treat as text
									node.Data = expr[:startIdx] + evaluated + expr[endIdx+1:]
								}
							} else {
								// Plain text - just set the data
								node.Data = expr[:startIdx] + evaluated + expr[endIdx+1:]
							}
						} else {
							// Original behavior for simple expressions
							attr := html.Attribute{
								Key: "p-text",
								Val: "`" + strings.ReplaceAll(strings.ReplaceAll(node.Data, "{", "${"), "\"", "'") + "`",
							}
							node.Parent.Attr = append(node.Parent.Attr, attr)
						}
					} else {
						// Original behavior
						attr := html.Attribute{
							Key: "p-text",
							Val: "`" + strings.ReplaceAll(strings.ReplaceAll(node.Data, "{", "${"), "\"", "'") + "`",
						}
						node.Parent.Attr = append(node.Parent.Attr, attr)
					}
				}
			}
			node.Data = evalAllBrackets(node.Data, fence)
		}
		if node.Type == html.ElementNode {
			tag := node.Data
			id := ""
			classes := []string{}
			scopedClass := getScopedClass(tag, "tag", scopedElements)

			if scopedClass == "" {
				if len(scopeSeed) > 0 && scopeSeed[0] != "" {
					// Deterministic class: repeated renders of the same seeded
					// component (inline SSR + p-comp-src registry source) share
					// scoped classes so one set of CSS rules styles both.
					scopedClass = scopedClassForSeed(scopeSeed[0], tag)
				} else {
					randomStr, err := generateRandom()
					if err != nil {
						log.Fatal(err)
					}
					scopedClass = "p-" + randomStr
				}
			}

			// Track attributes to remove
			attrsToRemove := []int{}

			for i, attr := range node.Attr {
				if attr.Key == "id" {
					id = attr.Val
				}
				if attr.Key == "class" {
					// Check if this class attribute has dynamic content
					hasDynamicContent := strings.Contains(attr.Val, "{") && strings.Contains(attr.Val, "}")

					classes = strings.Split(attr.Val, " ")
					alreadyScoped := false
					for _, class := range classes {
						if strings.HasPrefix(class, "p-") {
							alreadyScoped = true
							scopedClass = class
						}
					}

					// If not scoped yet, add the scoped class
					// For dynamic classes, we'll add it to the evaluated output later
					if !alreadyScoped && !hasDynamicContent {
						node.Attr[i].Val += " " + scopedClass
					}
				}
				// Extract classes from p-class attribute for CSS treeshaking
				if attr.Key == "p-class" {
					pClassNames := extractPClassNames(attr.Val)
					classes = append(classes, pClassNames...)
				}
				// Handle *value and *checked on input elements for 2-way binding
				if (attr.Key == "*value" || attr.Key == "*checked") && node.Data == "input" {
					expr := strings.TrimSpace(attr.Val)
					if strings.HasPrefix(expr, "{") && strings.HasSuffix(expr, "}") {
						varName := expr[1 : len(expr)-1]
						if usePattr {
							node.Attr = append(node.Attr, html.Attribute{
								Key: "p-model",
								Val: varName,
							})
						}
						// Add SSR attribute with evaluated value
						evaluated := evalJS(varName, fence)
						switch attr.Key {
						case "*value":
							node.Attr = append(node.Attr, html.Attribute{
								Key: "value",
								Val: fmt.Sprintf("%v", evaluated),
							})
						case "*checked":
							if isBoolAndTrue(evaluated) {
								node.Attr = append(node.Attr, html.Attribute{
									Key: "checked",
									Val: "",
								})
							}
						}
					} else {
						// No {expr}, just convert *attr to regular attr
						cleanKey := strings.TrimPrefix(attr.Key, "*")
						node.Attr = append(node.Attr, html.Attribute{
							Key: cleanKey,
							Val: evalAllBrackets(attr.Val, fence),
						})
					}
					attrsToRemove = append(attrsToRemove, i)
					continue
				}
				if strings.Contains(attr.Val, "{") && strings.Contains(attr.Val, "}") {
					if attr.Key != "p-external-props" && attr.Key != "p-text" && attr.Key != "p-scope" && attr.Key != "p-class" && !strings.HasPrefix(attr.Key, "p-attr") && !strings.HasPrefix(attr.Key, "p-on") && attr.Key != "p-model" && attr.Key != "p-comp" {
						if strings.HasPrefix(attr.Key, "on") {
							eventName := attr.Key[2:]
							expr := processEventHandler(attr.Val)
							if usePattr {
								node.Attr = append(node.Attr, html.Attribute{
									Key: "p-on:" + eventName,
									Val: expr,
								})
							}
							// Mark this attribute for removal
							attrsToRemove = append(attrsToRemove, i)
						} else {
							if usePattr {
								// Use p-class for dynamic class attributes to preserve static/scoped classes
								if attr.Key == "class" {
									pClassVal := "`" + strings.ReplaceAll(strings.ReplaceAll(attr.Val, "{", "${"), "\"", "'") + "`"
									node.Attr = append(node.Attr, html.Attribute{
										Key: "p-class",
										Val: pClassVal,
									})
									// Extract dynamic class names for CSS treeshaking
									pClassNames := extractPClassNames(pClassVal)
									classes = append(classes, pClassNames...)
									// Evaluate dynamic class and add scoped class to static attribute
									evaluated := evalAllBrackets(attr.Val, fence)
									node.Attr = append(node.Attr, html.Attribute{Key: "p-class-ssr", Val: evaluated})
									node.Attr[i].Val = strings.TrimSpace(evaluated + " " + scopedClass)
								} else {
									node.Attr = append(node.Attr, html.Attribute{
										Key: "p-attr:" + attr.Key,
										Val: pattrAttributeExpression(attr.Val),
									})
									if isBoolean, truthy := booleanAttributeState(attr, fence); isBoolean {
										if truthy {
											node.Attr[i].Val = ""
										} else {
											attrsToRemove = append(attrsToRemove, i)
										}
									} else {
										node.Attr[i].Val = evalAllBracketsForHydration(attr.Val, fence)
									}
								}
							} else if isBoolean, truthy := booleanAttributeState(attr, fence); isBoolean {
								if truthy {
									node.Attr[i].Val = ""
								} else {
									attrsToRemove = append(attrsToRemove, i)
								}
							} else {
								node.Attr[i].Val = evalAllBrackets(attr.Val, fence)
							}
						}
					}
				}
			}

			// Remove marked attributes (iterate backwards to maintain indices)
			for i := len(attrsToRemove) - 1; i >= 0; i-- {
				idx := attrsToRemove[i]
				node.Attr = append(node.Attr[:idx], node.Attr[idx+1:]...)
			}

			if len(classes) == 0 {
				node.Attr = append(node.Attr, html.Attribute{Key: "class", Val: scopedClass})
			}

			scopedElements = append(scopedElements, scopedElement{
				tag:         tag,
				id:          id,
				classes:     classes,
				scopedClass: scopedClass,
			})
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			traverseFunc(child)
		}
	}
	traverseFunc(node)

	return node, scopedElements
}

func processLoopIteration(markup string, loopFence string, forVar string, item any, scopeId int, index int, usePattr bool) string {
	nodes, err := parseNoFix(markup)
	if err != nil {
		return markup
	}

	pScopeVal := forVar + " = " + makeAttrStr(anyToString(item)) + ";"

	var buf strings.Builder
	for _, node := range nodes {
		if usePattr && node.Type == html.ElementNode {
			node.Attr = append(node.Attr, html.Attribute{Key: "p-scope", Val: pScopeVal})
			node.Attr = append(node.Attr, html.Attribute{Key: "p-for-key", Val: "s" + strconv.Itoa(scopeId) + ":" + strconv.Itoa(index)})
		}

		processLoopNode(node, loopFence, usePattr)

		if err := html.Render(&buf, node); err != nil {
			log.Fatal(err)
		}
	}
	return buf.String()
}

func processLoopNode(node *html.Node, loopFence string, usePattr bool) {
	if node.Type == html.TextNode {
		if strings.Contains(node.Data, "{") && strings.Contains(node.Data, "}") {
			if p := node.Parent; p != nil && p.Data == "script" {
				for _, attr := range p.Attr {
					if attr.Key == "type" && attr.Val == "application/json" {
						return
					}
				}
			}
			startIdx := strings.Index(node.Data, "{")
			if startIdx != -1 {
				if endIdx := matchingExpressionBrace(node.Data, startIdx); endIdx != -1 {
					innerExpr := node.Data[startIdx : endIdx+1]
					if parsed := ParseExpression(innerExpr[1 : len(innerExpr)-1]); len(parsed.Modifiers) > 0 {
						if usePattr {
							attrKey, attrValue := ProcessExpression(innerExpr)
							node.Parent.Attr = append(node.Parent.Attr, html.Attribute{Key: attrKey, Val: attrValue})
						}
						evaluated, isHTML := evalExpressionModifiers(innerExpr[1:len(innerExpr)-1], loopFence)
						if isHTML {
							htmlNodes, err := parseNoFix(evaluated)
							if err == nil && len(htmlNodes) > 0 {
								afterText := node.Data[endIdx+1:]
								node.Data = node.Data[:startIdx]
								nextSibling := node.NextSibling
								for _, n := range htmlNodes {
									node.Parent.InsertBefore(n, nextSibling)
								}
								if afterText != "" {
									node.Parent.InsertBefore(&html.Node{Type: html.TextNode, Data: afterText}, nextSibling)
								}
								return
							}
						}
						node.Data = node.Data[:startIdx] + evaluated + node.Data[endIdx+1:]
						return
					}
				}
			}
			if usePattr {
				attr := html.Attribute{
					Key: "p-text",
					Val: "`" + strings.ReplaceAll(strings.ReplaceAll(node.Data, "{", "${"), "\"", "'") + "`",
				}
				node.Parent.Attr = append(node.Parent.Attr, attr)
			}
		}
		node.Data = evalAllBrackets(node.Data, loopFence)
	}
	if node.Type == html.ElementNode {
		// Track attributes to remove
		attrsToRemove := []int{}

		for i, attr := range node.Attr {
			// Handle *value and *checked on input elements for 2-way binding in loops
			if (attr.Key == "*value" || attr.Key == "*checked") && node.Data == "input" {
				expr := strings.TrimSpace(attr.Val)
				if strings.HasPrefix(expr, "{") && strings.HasSuffix(expr, "}") {
					varName := expr[1 : len(expr)-1]
					if usePattr {
						node.Attr = append(node.Attr, html.Attribute{
							Key: "p-model",
							Val: varName,
						})
					}
					// Add SSR attribute with evaluated value
					evaluated := evalJS(varName, loopFence)
					switch attr.Key {
					case "*value":
						node.Attr = append(node.Attr, html.Attribute{
							Key: "value",
							Val: fmt.Sprintf("%v", evaluated),
						})
					case "*checked":
						if isBoolAndTrue(evaluated) {
							node.Attr = append(node.Attr, html.Attribute{
								Key: "checked",
								Val: "",
							})
						}
					}
				} else {
					// No {expr}, just convert *attr to regular attr
					cleanKey := strings.TrimPrefix(attr.Key, "*")
					node.Attr = append(node.Attr, html.Attribute{
						Key: cleanKey,
						Val: evalAllBrackets(attr.Val, loopFence),
					})
				}
				attrsToRemove = append(attrsToRemove, i)
				continue
			}
			if strings.Contains(attr.Val, "{") && strings.Contains(attr.Val, "}") {
				if attr.Key != "p-external-props" && attr.Key != "p-text" && attr.Key != "p-scope" && attr.Key != "p-class" && !strings.HasPrefix(attr.Key, "p-attr") && !strings.HasPrefix(attr.Key, "p-on") && attr.Key != "p-model" && attr.Key != "p-comp" {
					if strings.HasPrefix(attr.Key, "on") {
						eventName := attr.Key[2:]
						expr := processEventHandler(attr.Val)
						if usePattr {
							node.Attr = append(node.Attr, html.Attribute{
								Key: "p-on:" + eventName,
								Val: expr,
							})
						}
						// Mark this attribute for removal
						attrsToRemove = append(attrsToRemove, i)
					} else {
						if usePattr {
							// Use p-class for dynamic class attributes to preserve static/scoped classes
							if attr.Key == "class" {
								node.Attr = append(node.Attr, html.Attribute{
									Key: "p-class",
									Val: "`" + strings.ReplaceAll(strings.ReplaceAll(attr.Val, "{", "${"), "\"", "'") + "`",
								})
								// Snapshot the directive's SSR value separately from static
								// and scoped classes so hydration can discard stale variants.
								node.Attr = append(node.Attr, html.Attribute{
									Key: "p-class-ssr",
									Val: evalAllBracketsForHydration(attr.Val, loopFence),
								})

							} else {
								node.Attr = append(node.Attr, html.Attribute{
									Key: "p-attr:" + attr.Key,
									Val: pattrAttributeExpression(attr.Val),
								})
							}
						}
						if isBoolean, truthy := booleanAttributeState(attr, loopFence); isBoolean {
							if truthy {
								node.Attr[i].Val = ""
							} else {
								attrsToRemove = append(attrsToRemove, i)
							}
						} else {
							node.Attr[i].Val = evalAllBracketsForHydration(attr.Val, loopFence)
						}
					}
				}
			}
		}

		// Remove marked attributes (iterate backwards to maintain indices)
		for i := len(attrsToRemove) - 1; i >= 0; i-- {
			idx := attrsToRemove[i]
			node.Attr = append(node.Attr[:idx], node.Attr[idx+1:]...)
		}
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		processLoopNode(child, loopFence, usePattr)
	}
}

func processLoopTemplate(markup string, loopFence string, usePattr bool) string {
	nodes, err := parseNoFix(markup)
	if err != nil {
		return markup
	}

	var buf strings.Builder
	for _, node := range nodes {
		processLoopNode(node, loopFence, usePattr)
		if err := html.Render(&buf, node); err != nil {
			log.Fatal(err)
		}
	}
	return buf.String()
}

// stripHTMLTags removes HTML tags from a string and returns plain text
func stripHTMLTags(html string) string {
	var result strings.Builder
	inTag := false
	for _, ch := range html {
		if ch == '<' {
			inTag = true
			continue
		}
		if ch == '>' {
			inTag = false
			continue
		}
		if !inTag {
			result.WriteRune(ch)
		}
	}
	return result.String()
}

// trimHTML trims HTML content to maxLen visible characters while preserving HTML structure
func trimHTML(html string, maxLen int) string {
	if maxLen <= 0 {
		return html
	}

	type token struct {
		isTag bool
		data  string
	}

	// Parse into tokens
	var tokens []token
	var current strings.Builder
	inTag := false

	for _, ch := range html {
		if ch == '<' {
			if current.Len() > 0 {
				tokens = append(tokens, token{isTag: inTag, data: current.String()})
				current.Reset()
			}
			inTag = true
			current.WriteRune(ch)
		} else if ch == '>' {
			current.WriteRune(ch)
			tokens = append(tokens, token{isTag: true, data: current.String()})
			current.Reset()
			inTag = false
		} else {
			current.WriteRune(ch)
		}
	}
	if current.Len() > 0 {
		tokens = append(tokens, token{isTag: inTag, data: current.String()})
	}

	// Build output with trim
	var result strings.Builder
	visibleCount := 0
	trimmed := false
	openTags := []string{}

	for i, tok := range tokens {
		if tok.isTag {
			// Check if it's an opening or closing tag
			data := strings.TrimSpace(tok.data)
			if strings.HasPrefix(data, "</") {
				// Closing tag
				if !trimmed {
					result.WriteString(tok.data)
					// Pop from open tags
					if len(openTags) > 0 {
						openTags = openTags[:len(openTags)-1]
					}
				}
			} else if strings.HasSuffix(data, "/>") || strings.HasSuffix(data, "/ >") {
				// Self-closing tag
				if !trimmed {
					result.WriteString(tok.data)
				}
			} else {
				// Opening tag
				if !trimmed {
					result.WriteString(tok.data)
					// Extract tag name
					tagName := extractTagName(data)
					if tagName != "" {
						openTags = append(openTags, tagName)
					}
				}
			}
		} else {
			// Text content
			if trimmed {
				continue
			}

			remaining := maxLen - visibleCount
			if remaining <= 0 {
				trimmed = true
				result.WriteString("...")
				break
			}

			textRunes := []rune(tok.data)
			if len(textRunes) <= remaining {
				result.WriteString(tok.data)
				visibleCount += len(textRunes)
			} else {
				result.WriteString(string(textRunes[:remaining]))
				result.WriteString("...")
				visibleCount = maxLen
				trimmed = true
				break
			}
		}

		// Check if we need to close remaining tags
		if trimmed && i == len(tokens)-1 {
			break
		}
	}

	// Close any open tags in reverse order
	for i := len(openTags) - 1; i >= 0; i-- {
		result.WriteString("</" + openTags[i] + ">")
	}

	return result.String()
}

// sanitizeHTML removes all HTML tags except those in the allowed list
func sanitizeHTML(input string, allowedTags []string) string {
	if len(allowedTags) == 0 {
		return stripHTMLTags(input)
	}

	// Create a map for faster lookup
	allowed := make(map[string]bool)
	for _, tag := range allowedTags {
		allowed[strings.ToLower(tag)] = true
	}

	var result strings.Builder
	var currentTag strings.Builder
	inTag := false

	for _, ch := range input {
		if ch == '<' {
			if inTag {
				// Malformed HTML - treat as text
				result.WriteRune('<')
				result.WriteString(currentTag.String())
				currentTag.Reset()
			}
			inTag = true
			currentTag.WriteRune(ch)
		} else if ch == '>' {
			currentTag.WriteRune(ch)
			if inTag {
				tagContent := currentTag.String()
				// Check if this tag is allowed
				tagName := extractTagName(tagContent)

				// Allow the tag if it's in the allowed list
				if tagName != "" && allowed[strings.ToLower(tagName)] {
					result.WriteString(tagContent)
				}
				// Otherwise, skip the tag entirely

				currentTag.Reset()
				inTag = false
			}
		} else {
			if inTag {
				currentTag.WriteRune(ch)
			} else {
				result.WriteRune(ch)
			}
		}
	}

	// Handle any unclosed tag at the end
	if inTag && currentTag.Len() > 0 {
		result.WriteString(currentTag.String())
	}

	return result.String()
}

// extractTagName extracts the tag name from an HTML tag
func extractTagName(tag string) string {
	// Remove < and >
	tag = strings.TrimPrefix(tag, "<")
	tag = strings.TrimSuffix(tag, ">")
	tag = strings.TrimSpace(tag)

	// Get first word (tag name)
	parts := strings.Fields(tag)
	if len(parts) == 0 {
		return ""
	}

	name := parts[0]
	// Remove any attributes
	if idx := strings.IndexAny(name, " \t\n\r"); idx != -1 {
		name = name[:idx]
	}

	return name
}

func getScopedClass(target string, targetType string, scopedElements []scopedElement) string {
	for _, elem := range scopedElements {
		if targetType == "tag" && elem.tag == target {
			return elem.scopedClass
		}
		if targetType == "id" && elem.id == target {
			return elem.scopedClass
		}
		if targetType == "class" {
			for _, class := range elem.classes {
				if class == target {
					return elem.scopedClass
				}
			}
		}
	}
	return ""
}
