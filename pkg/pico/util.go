package pico

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/dop251/goja"
	"golang.org/x/net/html"
)

// currentTemplatePath tracks which template file is being rendered,
// used to provide better error messages when JS evaluation fails.
var currentTemplatePath string

// suppressJSErrors suppresses evalJS error logging when true.
// This is set by evalControlTree when recursing into dead branches
// (e.g., {for} loops inside false {if} blocks during SSR with pattrEnabled)
// to avoid noisy "expected" errors that don't affect final output.
var suppressJSErrors bool

func generateRandom() (string, error) {
	chars := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	var bytes = make([]byte, 6)
	for i := range bytes {
		num, err := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		if err != nil {
			return "", err
		}
		bytes[i] = chars[num.Int64()]
	}
	return string(bytes), nil
}

// scopedClassForSeed derives a deterministic scoped class from a seed (e.g. a
// dynamic component's registry name) and tag name. Dynamic components render
// once for inline SSR and again into the p-comp-src client registry; both
// copies must carry the same scoped classes so a single set of CSS rules
// styles them no matter which copy is in the DOM.
func scopedClassForSeed(seed string, tag string) string {
	const chars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	h := fnv.New64a()
	h.Write([]byte(seed + ":" + tag))
	num := h.Sum64()
	class := make([]byte, 6)
	for i := range class {
		class[i] = chars[num%uint64(len(chars))]
		num /= uint64(len(chars))
	}
	return "p-" + string(class)
}

func templateParts(path string) (string, string, string, string) {
	c, err := os.ReadFile(path)
	if err != nil {
		log.Fatalf("Error reading Pico template %q: %v", path, err)
	}
	template := string(c)
	reFence := regexp.MustCompile(`(?s)---(.*?)---`)
	reScript := regexp.MustCompile(`(?s)<script>(.*?)</script>`)
	reStyle := regexp.MustCompile(`(?s)<style>(.*?)</style>`)
	fences := reFence.FindAllStringSubmatch(template, -1)
	scripts := reScript.FindAllStringSubmatch(template, -1)
	styles := reStyle.FindAllStringSubmatch(template, -1)
	if len(fences) > 1 {
		log.Fatal("Can only have one set of Fences (--- and ---) per template")
	}
	if len(scripts) > 1 {
		log.Fatal("Can only have one set of Script tags (<script></script>) per template")
	}
	if len(styles) > 1 {
		log.Fatal("Can only have one set of Style tags (<style></style>) per template")
	}
	markup := template
	fence := ""
	script := ""
	style := ""
	if len(fences) > 0 {
		wrapped_fence := fences[0][0]
		fence = fences[0][1]
		markup = strings.Replace(markup, wrapped_fence, "", 1)
	}
	if len(scripts) > 0 {
		wrapped_script := scripts[0][0]
		script = scripts[0][1]
		markup = strings.Replace(markup, wrapped_script, "", 1)
	}
	if len(styles) > 0 {
		wrapped_style := styles[0][0]
		style = styles[0][1]
		markup = strings.Replace(markup, wrapped_style, "", 1)
	}
	return markup, fence, script, style
}

// rePropList matches a declaration of two or more props without defaults.
var rePropList = regexp.MustCompile(`\bprop\s+([a-zA-Z_$][a-zA-Z0-9_$]*(?:\s*,\s*[a-zA-Z_$][a-zA-Z0-9_$]*)+)\s*;`)

func expandPropLists(fence string) string {
	return rePropList.ReplaceAllStringFunc(fence, func(declaration string) string {
		names := strings.Split(rePropList.FindStringSubmatch(declaration)[1], ",")
		for i := range names {
			names[i] = strings.TrimSpace(names[i])
		}
		return "prop " + strings.Join(names, "; prop ") + ";"
	})
}

func setProps(fence string, props map[string]any, spreadProps ...bool) (string, string) {
	fence = expandPropLists(fence)
	pScopeExp := fence
	hasSpreadProps := len(spreadProps) > 0 && spreadProps[0]

	// The names and values are content. A name is matched literally, and each
	// value goes in as a placeholder that is replaced only after the rewrites
	// below, in one pass, so nothing in a value is read as frontmatter: not
	// "$1" (a reference to the match), "prop x;" (another prop) or
	// "let"/"const" (a declaration needing a semicolon).
	var values []string
	externals := map[string]any{}
	for name, value := range props {
		// A prop's name is an identifier; any other key can't be a prop, and
		// matched literally it could spell out a stretch of the template.
		if !rePropName.MatchString(name) {
			continue
		}
		reProp := regexp.MustCompile(fmt.Sprintf(`prop (%s)(\s?=\s?(.*?))?;`, regexp.QuoteMeta(name)))
		if !hasSpreadProps {
			pScopeExp = reProp.ReplaceAllLiteralString(pScopeExp, "")
		}
		placeholder := "\uE002" + strconv.Itoa(len(values)) + "\uE003"
		if external, ok := value.(ExternalProp); ok {
			externalName := "__pico_external_" + strconv.Itoa(len(externals))
			externals[externalName] = external.Value
			values = append(values, externalName)
		} else {
			values = append(values, anyToString(value))
		}
		fence = reProp.ReplaceAllLiteralString(fence, "let "+name+" = "+placeholder+";")
	}

	rePropDefaults := regexp.MustCompile(`prop\s([a-zA-Z_$]*)(\s?=\s?(.*?))?;`)
	fence = rePropDefaults.ReplaceAllString(fence, "let $1$2;")
	if hasSpreadProps {
		pScopeExp = rePropDefaults.ReplaceAllStringFunc(pScopeExp, func(declaration string) string {
			match := rePropDefaults.FindStringSubmatch(declaration)
			fallback := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(match[2]), "="))
			if fallback == "" {
				fallback = "undefined"
			}
			return fmt.Sprintf("%s = Object.prototype.hasOwnProperty.call(_p_target, '%s') ? %s : %s;", match[1], match[1], match[1], fallback)
		})
	} else {
		pScopeExp = rePropDefaults.ReplaceAllString(pScopeExp, "$1$2;")
	}

	// Ensure the fence ends with a semicolon (if it doesn't already)
	// This handles the case where the last statement omits the trailing semicolon
	// This is critical because JS allows omitting semicolons, but when we convert to
	// single-line, we need them to separate statements
	//
	// Apply to both fence (used for JS evaluation) and pScopeExp (used for p-scope attribute)
	fence = strings.TrimSpace(fence)
	if fence != "" && !strings.HasSuffix(fence, ";") {
		fence = fence + ";"
	}
	pScopeExp = strings.TrimSpace(pScopeExp)
	if pScopeExp != "" && !strings.HasSuffix(pScopeExp, ";") {
		pScopeExp = pScopeExp + ";"
	}

	// First, ensure all variable declarations end with semicolons
	// Add semicolons before let/var/const keywords if missing
	reAddSemicolon := regexp.MustCompile(`([^;\s])\s*((?:let|const|var)\s)`)
	fence = reAddSemicolon.ReplaceAllString(fence, "$1;$2")
	pScopeExp = reAddSemicolon.ReplaceAllString(pScopeExp, "$1;$2")

	// Strip let/const/var keywords
	// Handle simple pattern: (let|var|const) varName...
	reLocalVars := regexp.MustCompile(`(?:let|const|var)\s+`)
	pScopeExp = reLocalVars.ReplaceAllString(pScopeExp, "")

	fence = rePropValue.ReplaceAllStringFunc(fence, func(m string) string {
		i, err := strconv.Atoi(m[len("\uE002") : len(m)-len("\uE003")])
		if err != nil || i >= len(values) {
			return m // (not one of ours)
		}
		return values[i]
	})

	pScopeExp = makeAttrStr(pScopeExp)
	externalPropBindings[fence] = externals
	return fence, pScopeExp
}

// rePropValue matches the placeholders setProps puts in for props' values.
var rePropValue = regexp.MustCompile(`\x{E002}\d+\x{E003}`)

// rePropName matches a JavaScript identifier.
var rePropName = regexp.MustCompile(`^[\p{L}\p{Nl}_$][\p{L}\p{Nl}\p{Mn}\p{Mc}\p{Nd}\p{Pc}_$]*$`)

func makeAttrStr(str string) string {
	str = stripLineComments(str)

	str = strings.TrimSpace(str)
	// Replace line breaks and tabs with empty string, but preserve spacing around operators
	str = strings.ReplaceAll(str, "\t", "")
	str = strings.ReplaceAll(str, "\n", "")

	return str
}

// stripLineComments removes JavaScript line comments without treating the //
// in quoted values such as URLs as the start of a comment.
func stripLineComments(str string) string {
	var result strings.Builder
	var quote byte
	escaped := false
	comment := false

	for index := 0; index < len(str); index++ {
		char := str[index]
		if comment {
			if char == '\n' {
				comment = false
				result.WriteByte(char)
			}
			continue
		}
		if escaped {
			result.WriteByte(char)
			escaped = false
			continue
		}
		if quote != 0 {
			result.WriteByte(char)
			if char == '\\' {
				escaped = true
			} else if char == quote {
				quote = 0
			}
			continue
		}
		if char == '"' || char == '\'' || char == '`' {
			quote = char
			result.WriteByte(char)
			continue
		}
		if char == '/' && index+1 < len(str) && str[index+1] == '/' {
			comment = true
			index++
			continue
		}
		result.WriteByte(char)
	}
	return result.String()
}

func pattrAttributeExpression(value string) string {
	// A template literal is already a complete Pattr expression. Its ${...}
	// interpolation is not a separate Pico attribute expression to evaluate.
	if strings.HasPrefix(value, "`") && strings.HasSuffix(value, "`") {
		return value
	}
	if strings.HasPrefix(value, "{") && matchingExpressionBrace(value, 0) == len(value)-1 {
		return value[1 : len(value)-1]
	}
	return "`" + strings.ReplaceAll(strings.ReplaceAll(value, "{", "${"), "\"", "'") + "`"
}

// booleanAttributes are the HTML attributes that count as on whenever they are
// present, whatever their value.
var booleanAttributes = map[string]bool{
	"allowfullscreen": true, "async": true, "autofocus": true, "autoplay": true,
	"checked": true, "controls": true, "default": true, "defer": true,
	"disabled": true, "formnovalidate": true, "hidden": true, "inert": true, "ismap": true,
	"itemscope": true, "loop": true, "multiple": true, "muted": true,
	"nomodule": true, "novalidate": true, "open": true, "playsinline": true,
	"readonly": true, "required": true, "reversed": true, "selected": true,
}

// booleanAttributeState reports whether attr is a boolean attribute set from a
// single {expression} and, if so, whether that expression is truthy. A falsy
// value leaves the attribute out of the rendered HTML; a truthy one writes the
// bare name.
func booleanAttributeState(attr html.Attribute, fence string) (isBoolean, truthy bool) {
	if !booleanAttributes[strings.ToLower(attr.Key)] {
		return false, false
	}
	val := strings.TrimSpace(attr.Val)
	if !strings.HasPrefix(val, "{") || matchingExpressionBrace(val, 0) != len(val)-1 {
		return false, false
	}
	return true, isTruthy(evalJS(val[1:len(val)-1], fence))
}

// isTruthy follows JavaScript truthiness.
func isTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0 && !math.IsNaN(x)
	}
	return true
}

func evalAllBrackets(str string, fence string) string {
	for {
		startPos := strings.IndexRune(str, '{')
		if startPos == -1 {
			break
		}
		endPos := matchingExpressionBrace(str, startPos)
		if endPos == -1 {
			break
		}
		jsCode := str[startPos+1 : endPos]
		evaluated := fmt.Sprintf("%v", evalJS(jsCode, fence))
		str = str[0:startPos] + evaluated + str[endPos+1:]
	}
	return str
}

// matchingExpressionBrace finds the closing brace for a JavaScript expression.
// Braces inside quoted strings are ignored, while ${...} interpolations inside
// template literals are tracked as JavaScript rather than literal text.
func matchingExpressionBrace(str string, startPos int) int {
	depth := 1
	var quote rune
	escaped := false
	skipNext := false
	var interpolationDepths []int

	for i, char := range str[startPos+1:] {
		if skipNext {
			skipNext = false
			continue
		}
		pos := startPos + 1 + i
		if escaped {
			escaped = false
			continue
		}
		if quote != 0 {
			if char == '\\' {
				escaped = true
				continue
			}
			if quote == '`' && char == '$' && pos+1 < len(str) && str[pos+1] == '{' {
				depth++
				interpolationDepths = append(interpolationDepths, depth)
				quote = 0
				skipNext = true
				continue
			}
			if char == quote {
				quote = 0
			}
			continue
		}

		switch char {
		case '\'', '"', '`':
			quote = char
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return pos
			}
			if len(interpolationDepths) > 0 && depth == interpolationDepths[len(interpolationDepths)-1]-1 {
				interpolationDepths = interpolationDepths[:len(interpolationDepths)-1]
				quote = '`'
			}
		}
	}
	return -1
}

func evalAllBracketsForHydration(str string, fence string) string {
	// A Pattr-bound attribute is evaluated again with the component's props in
	// the browser. SSR evaluation is best-effort for registry and unresolved
	// client scopes, so don't report those expected evaluation failures.
	wasSuppressed := suppressJSErrors
	suppressJSErrors = true
	defer func() { suppressJSErrors = wasSuppressed }()
	return evalAllBrackets(str, fence)
}

func evalJS(jsCode string, fence string) any {
	if expr, base, ok := shadowLoopVars(jsCode, fence); ok {
		return evalJS(expr, base)
	}
	if v, ok := evalParsed(jsCode, fence); ok {
		return v
	}
	vm := goja.New()
	for name, value := range externalPropBindings[fence] {
		if err := vm.Set(name, value); err != nil {
			return ""
		}
	}
	goja_value, err := vm.RunString(fence + jsCode)
	if err != nil {
		// Use a fresh VM to check if the fence itself is valid.
		// Re-using the same vm after a failed RunString can cause false
		// "already declared" SyntaxErrors because let/const bindings from
		// the first (failed) run still exist in the VM's scope.
		fenceVm := goja.New()
		for name, value := range externalPropBindings[fence] {
			_ = fenceVm.Set(name, value)
		}
		_, fenceErr := fenceVm.RunString(fence)
		if fenceErr != nil {
			if !suppressJSErrors {
				if currentTemplatePath != "" {
					log.Printf("Frontmatter/Fence Error in %s: %v", currentTemplatePath, fenceErr)
				} else {
					log.Printf("Frontmatter/Fence Error: %v", fenceErr)
				}
			}
		}
		// Log error to help diagnose fence/JS issues
		if !suppressJSErrors {
			if currentTemplatePath != "" {
				log.Printf("Error evaluating JS expression '%s' in %s: %v", jsCode, currentTemplatePath, err)
			} else {
				log.Printf("Error evaluating JS expression '%s': %v", jsCode, err)
			}
		}
		return ""
	}
	return goja_value.Export()
}

func isUpper(c byte) bool {
	return c >= 'A' && c <= 'Z'
}

func getComponents(path, fence string) (string, []Component) {
	parentCompDir := filepath.Dir(path)
	components := []Component{}
	reImport := regexp.MustCompile(`import\s+([A-Za-z_][A-Za-z_0-9]*)\s+from\s*"([^"]+)";`)
	for _, line := range strings.Split(fence, "\n") {
		match := reImport.FindStringSubmatch(line)
		if len(match) > 1 {
			compName := match[1]
			compPath := match[2]
			// Resolve component path relative to the current template's directory
			if !filepath.IsAbs(compPath) {
				compPath = filepath.Join(parentCompDir, compPath)
			}
			components = append(components, Component{
				Name: compName,
				Path: compPath,
			})
			fence = reImport.ReplaceAllString(fence, "")
		}
	}
	return fence, components
}

func resolveComponentPath(components []Component, name, templatePath string) (string, error) {
	for _, comp := range components {
		if comp.Name == name {
			return comp.Path, nil
		}
	}
	return "", fmt.Errorf("Component <%s> is used in %s but is not imported; add `import %s from \"...\";` to that file", name, templatePath, name)
}

func getCompArgs(comp_decl string) CompProps {
	comp_args := strings.SplitAfter(comp_decl, "}")
	compProps := CompProps{
		Regular: map[string]any{},
		Sync:    map[string]any{},
	}

	for _, comp_arg := range comp_args {
		comp_arg = strings.TrimSpace(comp_arg)

		// Handle {...object} syntax for spread props
		if strings.HasPrefix(comp_arg, "{...") && strings.HasSuffix(comp_arg, "}") {
			compProps.Spread = append(compProps.Spread, strings.TrimSuffix(strings.TrimPrefix(comp_arg, "{..."), "}"))
			continue
		}

		// Handle {*myVar} syntax for sync props
		if strings.HasPrefix(comp_arg, "{*") && strings.HasSuffix(comp_arg, "}") {
			prop_name := strings.Trim(strings.TrimPrefix(comp_arg, "{"), "*}")
			compProps.Sync[prop_name] = prop_name
			continue
		}

		// Handle {myVar} syntax for regular props
		if strings.HasPrefix(comp_arg, "{") && strings.HasSuffix(comp_arg, "}") {
			prop_name := strings.Trim(comp_arg, "{}")
			compProps.Regular[prop_name] = prop_name
			continue
		}

		// Handle *myVar={value} syntax for sync props
		if strings.HasPrefix(comp_arg, "*") && strings.Contains(comp_arg, "={") && strings.HasSuffix(comp_arg, "}") {
			nameEndPos := strings.IndexRune(comp_arg, '=')
			prop_name := strings.TrimPrefix(comp_arg[0:nameEndPos], "*")

			valueStartPos := strings.IndexRune(comp_arg, '{')
			valueEndPos := strings.IndexRune(comp_arg, '}')

			compProps.Sync[prop_name] = comp_arg[valueStartPos+1 : valueEndPos]
			continue
		}

		// Handle myVar={value} syntax for regular props
		if strings.Contains(comp_arg, "={") && strings.HasSuffix(comp_arg, "}") {
			nameEndPos := strings.IndexRune(comp_arg, '=')
			prop_name := comp_arg[0:nameEndPos]

			valueStartPos := strings.IndexRune(comp_arg, '{')
			valueEndPos := strings.IndexRune(comp_arg, '}')

			compProps.Regular[prop_name] = comp_arg[valueStartPos+1 : valueEndPos]
		}
	}
	return compProps
}

func formatArray(value any) string {
	val := reflect.ValueOf(value)
	var elements []string
	for i := 0; i < val.Len(); i++ {
		elem := val.Index(i).Interface()
		elements = append(elements, anyToString(elem))
	}
	return "[" + strings.Join(elements, ", ") + "]"
}

var reJSIdentifier = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

func formatObject(value any) string {
	val := reflect.ValueOf(value)
	if val.Kind() != reflect.Map {
		return ""
	}

	keys := val.MapKeys()
	keyInterfaces := make([]interface{}, len(keys))
	for i, key := range keys {
		keyInterfaces[i] = key.Interface()
	}

	sort.Slice(keyInterfaces, func(i, j int) bool {
		return fmt.Sprintf("%v", keyInterfaces[i]) < fmt.Sprintf("%v", keyInterfaces[j])
	})

	var pairs []string
	for _, key := range keyInterfaces {
		value := val.MapIndex(reflect.ValueOf(key))
		keyStr := fmt.Sprintf("%v", key)
		if !reJSIdentifier.MatchString(keyStr) {
			keyStr = strconv.Quote(keyStr)
		}
		pairs = append(pairs, fmt.Sprintf("%s: %v", keyStr, anyToString(value.Interface())))
	}

	return "{" + strings.Join(pairs, ", ") + "}"
}

func formatElement(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case string:
		return strconv.Quote(v)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	default:
		return "unknown type"
	}
}

func anyToString(value any) string {
	// Props and loop items are written into generated JS source. JSON is valid JS
	// literal syntax: it quotes object keys and handles null, which the hand-rolled
	// formatter below rendered as `unknown type` and bare keys (a syntax error).
	if external, ok := value.(ExternalProp); ok {
		return external.serialized
	}
	if b, err := json.Marshal(value); err == nil {
		return string(b)
	}
	val := reflect.ValueOf(value)
	switch val.Kind() {
	case reflect.Array, reflect.Slice:
		return formatArray(value)
	case reflect.Map:
		return formatObject(value)
	default:
		return formatElement(value)
	}
}

func flattenCompArgs(m map[string]any, spreads ...[]string) string {
	parts := []string{}
	for _, spreadGroup := range spreads {
		for _, expression := range spreadGroup {
			parts = append(parts, fmt.Sprintf("{...%s};", expression))
		}
	}
	for k, v := range m {
		value := v
		if _, ok := v.(ExternalProp); ok {
			// The external value is loaded into the client scope under its prop
			// name. Serializing it into p-scope would defeat externalization.
			value = k
		}
		parts = append(parts, fmt.Sprintf("%s = %s;", k, value))
	}
	return strings.ReplaceAll(makeAttrStr(strings.Join(parts, " ")), `\'`, `'`)
}

func isBoolAndTrue(value any) bool {
	if b, ok := value.(bool); ok && b {
		return true
	}
	return false
}

func processEventHandler(attrVal string) string {
	expr := strings.TrimSpace(attrVal)
	if strings.HasPrefix(expr, "{") && strings.HasSuffix(expr, "}") {
		return expr[1 : len(expr)-1]
	}
	re := regexp.MustCompile(`\{(.*?)\}`)
	return re.ReplaceAllString(expr, "${1}")
}
