package pico

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func writeFixture(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeCompFixtures creates a components/ directory with hero and quote comps.
func writeCompFixtures(t *testing.T, dir string) {
	t.Helper()
	writeFixture(t, filepath.Join(dir, "components", "hero.pico"), `---
prop fields = {};
---

<section class="hero">
	<h2>{fields.title}</h2>
	{for let item of fields.items}
		<span class="hero-item">{item}</span>
	{/for}
</section>

<style>
	.hero {
		color: red;
	}
	.hero-item {
		color: pink;
	}
</style>
`)
	writeFixture(t, filepath.Join(dir, "components", "quote.pico"), `---
prop fields = {};
---

<blockquote class="quote">{fields.text}</blockquote>

<style>
	.quote {
		color: blue;
	}
</style>
`)
}

func TestDynamicCompResolved(t *testing.T) {
	dir := t.TempDir()
	writeCompFixtures(t, dir)
	writeFixture(t, filepath.Join(dir, "page.pico"), `---
let comp = "hero";
let heroFields = {title: "Welcome"};
---

<!DOCTYPE html>
<html>
<head></head>
<body>
	<main>
		<="./components/{comp}.pico" fields={heroFields} />
	</main>
</body>
</html>
`)

	markup, _, _ := RenderRoot(filepath.Join(dir, "page.pico"), map[string]any{})

	// Inert anchor with the unevaluated (client-resolvable) expression,
	// immediately followed by the SSR'd component markup.
	anchor := `<template p-comp="` + "`./components/${comp}.pico`" + `"`
	if !strings.Contains(markup, anchor) {
		t.Errorf("Expected p-comp anchor %s, got: %s", anchor, markup)
	}

	// SSR content is stamped with p-comp-node for hydration adoption.
	if !strings.Contains(markup, `p-comp-node="./components/hero.pico"`) {
		t.Errorf("Expected p-comp-node on SSR content, got: %s", markup)
	}

	// Registry entry is emitted at the end of <body>.
	regIdx := strings.Index(markup, `<template p-comp-src="./components/hero.pico">`)
	bodyEnd := strings.Index(markup, "</body>")
	if regIdx == -1 || bodyEnd == -1 || regIdx > bodyEnd {
		t.Errorf("Expected registry entry before </body>, got: %s", markup)
	}
	registry := markup[regIdx:bodyEnd]
	// Registry source carries live bindings, not just baked text.
	if !strings.Contains(registry, "p-text=\"`${fields.title}`\"") {
		t.Errorf("Expected p-text binding in registry source, got: %s", registry)
	}
	// Prop expressions stay unevaluated so client scopes resolve them.
	if !strings.Contains(registry, `p-scope="fields = heroFields;"`) {
		t.Errorf("Expected unevaluated p-scope props in registry source, got: %s", registry)
	}
	// Registry source is not itself stamped as SSR comp content.
	if strings.Contains(registry, "p-comp-node") {
		t.Errorf("Registry source should not carry p-comp-node, got: %s", registry)
	}
}

func TestNestedDynamicCompPreservesInnerSSRMarker(t *testing.T) {
	dir := t.TempDir()
	writeCompFixtures(t, dir)
	writeFixture(t, filepath.Join(dir, "wrapper.pico"), `---
prop comps = [];
---
{for let comp of comps}
<="./components/{comp.name}.pico" fields={comp.fields} />
{/for}
`)
	writeFixture(t, filepath.Join(dir, "page.pico"), `---
let comps = [{name: "hero", fields: {title: "Welcome"}}];
---
<html><head></head><body><="./wrapper.pico" comps={comps} /></body></html>
`)

	markup, _, _ := RenderRoot(filepath.Join(dir, "page.pico"), map[string]any{})
	inline := markup[:strings.Index(markup, `<template p-comp-src=`)]
	section := regexp.MustCompile(`<section[^>]*class="hero[^"]*"[^>]*>`).FindString(inline)
	if !strings.Contains(section, `p-comp-node="./components/hero.pico"`) {
		t.Fatalf("expected the inner dynamic component to retain its SSR marker, got %s in %s", section, inline)
	}
	if strings.Contains(section, `p-comp-node="./wrapper.pico"`) {
		t.Fatalf("outer component overwrote the inner SSR marker: %s", section)
	}
}

func TestDynamicCompInLoop(t *testing.T) {
	loopScopeCounter = 0
	dir := t.TempDir()
	writeCompFixtures(t, dir)
	writeFixture(t, filepath.Join(dir, "page.pico"), `---
let comps = [
	{name: "hero", fields: {title: "Welcome", items: ["a", "b"]}},
	{name: "quote", fields: {text: "Nice"}}
];
---

<!DOCTYPE html>
<html>
<head></head>
<body>
	<main>
		{for let comp of comps}
			<="./components/{comp.name}.pico" fields={comp.fields} />
		{/for}
	</main>
</body>
</html>
`)

	markup, _, _ := RenderRoot(filepath.Join(dir, "page.pico"), map[string]any{})

	// The client loop template contains only the anchor (content is inflated
	// from the registry on re-render, never baked from the first item).
	forStart := strings.Index(markup, `<template p-for="comp of comps"`)
	if forStart == -1 {
		t.Fatalf("Expected p-for template, got: %s", markup)
	}
	openEnd := strings.Index(markup[forStart:], ">")
	rest := markup[forStart+openEnd+1:]
	firstClose := strings.Index(rest, "</template>") // anchor close
	secondClose := strings.Index(rest[firstClose+1:], "</template>") + firstClose + 1
	tplContent := rest[:secondClose]
	if !strings.Contains(tplContent, `<template p-comp="`+"`./components/${comp.name}.pico`") {
		t.Errorf("Expected p-comp anchor inside p-for template, got: %s", tplContent)
	}
	if strings.Contains(tplContent, "<section") || strings.Contains(tplContent, "Welcome") {
		t.Errorf("p-for template should not contain baked comp markup, got: %s", tplContent)
	}

	// Each SSR iteration has its own anchor + p-comp-node content, both keyed.
	if !strings.Contains(markup, `p-comp-node="./components/hero.pico"`) {
		t.Errorf("Expected hero SSR content, got: %s", markup)
	}
	if !strings.Contains(markup, `p-comp-node="./components/quote.pico"`) {
		t.Errorf("Expected quote SSR content, got: %s", markup)
	}
	if !strings.Contains(markup, `p-for-key="s0:0"`) || !strings.Contains(markup, `p-for-key="s0:1"`) {
		t.Errorf("Expected keyed SSR iterations, got: %s", markup)
	}
	// The in-loop anchors carry the item's p-for-key too (grouping continuity).
	// (Matched without the p-scope value, whose serialisation isn't what's tested.)
	keyedAnchor := regexp.MustCompile(`<template p-comp="` + regexp.QuoteMeta("`./components/${comp.name}.pico`") + `" p-scope="comp = [^"]*hero[^"]*" p-for-key="s0:0"`)
	if !keyedAnchor.MatchString(markup) {
		t.Errorf("Expected keyed in-loop anchor %s, got: %s", keyedAnchor, markup)
	}

	// One registry entry per resolved key, at the end of <body>.
	heroReg := strings.Index(markup, `<template p-comp-src="./components/hero.pico">`)
	quoteReg := strings.Index(markup, `<template p-comp-src="./components/quote.pico">`)
	bodyEnd := strings.Index(markup, "</body>")
	if heroReg == -1 || quoteReg == -1 || heroReg > bodyEnd || quoteReg > bodyEnd {
		t.Errorf("Expected both registry entries before </body>, got: %s", markup)
	}
	registry := markup[heroReg:bodyEnd]
	// Registry sources carry no baked loop items/keys from any invocation.
	if strings.Contains(registry, "p-for-key") {
		t.Errorf("Registry sources should not contain baked p-for-key, got: %s", registry)
	}
	// ...but the comp's own client template is preserved for client rendering.
	if !strings.Contains(registry, `<template p-for="item of fields.items"`) {
		t.Errorf("Expected inner p-for template in hero registry source, got: %s", registry)
	}
}

func TestDynamicCompInLoopRegistersUnusedCandidates(t *testing.T) {
	dir := t.TempDir()
	writeCompFixtures(t, dir)
	writeFixture(t, filepath.Join(dir, "components", "unused.pico"), `---
prop fields = {};
---
<aside class="unused">{fields.title}</aside>
`)
	writeFixture(t, filepath.Join(dir, "page.pico"), `---
let comps = [{name: "hero", fields: {title: "Welcome", items: []}}];
---

<html><body>
{for let comp of comps}
	<="./components/{comp.name}.pico" fields={comp.fields} />
{/for}
</body></html>
`)

	markup, _, _ := RenderRoot(filepath.Join(dir, "page.pico"), map[string]any{})

	if strings.Contains(markup, `p-comp-node="./components/unused.pico"`) {
		t.Fatalf("Unused candidate should not be rendered inline: %s", markup)
	}
	if !strings.Contains(markup, `<template p-comp-src="./components/unused.pico">`) {
		t.Fatalf("Expected an unused component to be available for client insertion: %s", markup)
	}
}

func TestDynamicCompUnresolvable(t *testing.T) {
	dir := t.TempDir()
	writeCompFixtures(t, dir)
	writeFixture(t, filepath.Join(dir, "page.pico"), `---
let comp;
---

<!DOCTYPE html>
<html>
<head></head>
<body>
	<main>
		<="./components/{comp}.pico" />
	</main>
</body>
</html>

<style>
	main section {
		color: green;
	}
</style>
`)

	// Must not crash (previously log.Fatal'd on the missing file).
	markup, _, style := RenderRoot(filepath.Join(dir, "page.pico"), map[string]any{})

	// Anchor only, no inline content (nothing to SSR).
	if !strings.Contains(markup, `<template p-comp="`+"`./components/${comp}.pico`"+`"`) {
		t.Errorf("Expected p-comp anchor, got: %s", markup)
	}
	if strings.Contains(markup, "p-comp-node") {
		t.Errorf("Unresolvable comp should have no SSR content, got: %s", markup)
	}

	// Every candidate matching the path's static prefix is registered.
	if !strings.Contains(markup, `<template p-comp-src="./components/hero.pico">`) ||
		!strings.Contains(markup, `<template p-comp-src="./components/quote.pico">`) {
		t.Errorf("Expected globbed registry candidates, got: %s", markup)
	}

	// CSS treeshaking is disabled: the page style targets runtime-only markup,
	// and registry comp styles may match client-rendered loop items.
	if !strings.Contains(style, "green") {
		t.Errorf("Expected page style to survive treeshaking, got: %s", style)
	}
	if !strings.Contains(style, "pink") {
		t.Errorf("Expected registry comp style to survive treeshaking, got: %s", style)
	}
}

func TestDynamicCompUnresolvableSkipsCurrentTemplate(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, filepath.Join(dir, "friend.pico"), `---
prop fields = {};
---

<p class="friend">{fields.text}</p>
`)
	writeFixture(t, filepath.Join(dir, "page.pico"), `---
let comp;
---

<!DOCTYPE html>
<html>
<head></head>
<body>
	<main>
		<="./{comp}.pico" />
	</main>
</body>
</html>
`)

	markup, _, _ := RenderRoot(filepath.Join(dir, "page.pico"), map[string]any{})

	// The sibling comp is registered...
	if !strings.Contains(markup, `<template p-comp-src="./friend.pico">`) {
		t.Errorf("Expected sibling candidate in registry, got: %s", markup)
	}
	// ...but the template being rendered never registers itself (recursion guard).
	if strings.Contains(markup, `<template p-comp-src="./page.pico">`) {
		t.Errorf("Current template should not be registered as a candidate, got: %s", markup)
	}
}

func TestDynamicCompMissingFileNoBraces(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, filepath.Join(dir, "page.pico"), `---
---

<!DOCTYPE html>
<html>
<head></head>
<body>
	<main>
		<="./nope.pico" />
	</main>
</body>
</html>
`)

	markup, _, _ := RenderRoot(filepath.Join(dir, "page.pico"), map[string]any{})

	if !strings.Contains(markup, `<template p-comp="`+"`./nope.pico`"+`"`) {
		t.Errorf("Expected p-comp anchor, got: %s", markup)
	}
	if strings.Contains(markup, "p-comp-src") {
		t.Errorf("No registry entries expected for brace-less missing file, got: %s", markup)
	}
}

func TestDynamicCompNoPattrUnchanged(t *testing.T) {
	dir := t.TempDir()
	writeCompFixtures(t, dir)
	writeFixture(t, filepath.Join(dir, "page.pico"), `---
let comp = "hero";
---

<!DOCTYPE html>
<html>
<head></head>
<body>
	<main>
		<="./components/{comp}.pico" />
	</main>
</body>
</html>
`)

	// Legacy SSR-only mode: no anchors, no registry, content rendered inline.
	markup, _, _ := RenderRoot(filepath.Join(dir, "page.pico"), map[string]any{}, true)

	if strings.Contains(markup, "p-comp") {
		t.Errorf("Expected no p-comp markup with noPattr, got: %s", markup)
	}
	if !strings.Contains(markup, `<section class="hero`) {
		t.Errorf("Expected inline SSR content with noPattr, got: %s", markup)
	}
}

func TestDynamicCompInExternalContentFieldsLoop(t *testing.T) {
	dir := t.TempDir()
	writeCompFixtures(t, dir)
	writeFixture(t, filepath.Join(dir, "page.pico"), `---
prop content = {};
---

<!DOCTYPE html>
<html>
<head></head>
<body>
	<main>
		{for let section of content.fields.sections}
			<="./components/{section.component}.pico" fields={section.fields} />
		{/for}
	</main>
</body>
</html>
`)

	props := map[string]any{
		"content": map[string]any{
			"fields": map[string]any{
				"sections": []any{
					map[string]any{
						"component": "hero",
						"fields": map[string]any{
							"title": "Welcome",
							"items": []any{"a", "b"},
						},
					},
					map[string]any{
						"component": "quote",
						"fields":    map[string]any{"text": "Nice"},
					},
				},
			},
		},
	}

	markup, _, _ := RenderRoot(filepath.Join(dir, "page.pico"), props)

	if !strings.Contains(markup, `<template p-for="section of content.fields.sections"`) {
		t.Errorf("Expected client loop over external content fields, got: %s", markup)
	}
	for _, expected := range []string{
		`p-comp-node="./components/hero.pico"`,
		`p-comp-node="./components/quote.pico"`,
		`<template p-comp-src="./components/hero.pico">`,
		`<template p-comp-src="./components/quote.pico">`,
		`>Welcome</h2>`,
		`>Nice</blockquote>`,
	} {
		if !strings.Contains(markup, expected) {
			t.Errorf("Expected markup to contain %q, got: %s", expected, markup)
		}
	}
}

func TestStampCompNodeOwnsLoopTemplate(t *testing.T) {
	markup := `<template p-for="component of components" p-comp-node="./inner.pico"><template p-comp="component.name"></template></template><template p-comp="component.name" p-for-key="s1:0" p-comp-node="./inner.pico"></template><section p-comp-node="./inner.pico">Content</section>`
	got := stampCompNode(markup, "./outer.pico")
	for _, expected := range []string{
		`<template p-for="component of components" p-comp-node="./outer.pico">`,
		`<template p-comp="component.name" p-for-key="s1:0" p-comp-node="./inner.pico"></template>`,
		`<section p-comp-node="./inner.pico">Content</section>`,
	} {
		if !strings.Contains(got, expected) {
			t.Errorf("Expected markup to contain %q, got: %s", expected, got)
		}
	}
}

func TestDynamicCompNestedLoopItemsKeepTheirOwnContent(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, filepath.Join(dir, "components", "raw_html.pico"), `---
prop content;
---
<span>{content | html}</span>
`)
	writeFixture(t, filepath.Join(dir, "components", "split.pico"), `---
import RawHtml from "./raw_html.pico";
prop sections = [];
---
{for let section of sections}
<section>
<h2>{section.title}</h2>
{for let paragraph of section.paragraphs}<p><RawHtml content={paragraph} /></p>{/for}
</section>
{/for}
`)
	writeFixture(t, filepath.Join(dir, "page.pico"), `---
prop components = [];
---
<!DOCTYPE html><html><head></head><body>
{for let component of components}<="./components/{component.name}.pico" {...component.fields} />{/for}
</body></html>
`)
	markup, _, _ := RenderRoot(filepath.Join(dir, "page.pico"), map[string]any{
		"components": []any{map[string]any{"name": "split", "fields": map[string]any{
			"sections": []any{
				map[string]any{"title": "First", "paragraphs": []any{"First one", "First two"}},
				map[string]any{"title": "Second", "paragraphs": []any{"Second one", "Second two"}},
			},
		}}},
	})
	ssr := strings.SplitN(markup, `<template p-comp-src=`, 2)[0]
	first := strings.Index(ssr, ">First</h2>")
	second := strings.LastIndex(ssr, ">Second</h2>")
	if first == -1 || second == -1 || second <= first {
		t.Fatalf("Expected consecutive SSR sections, got: %s", ssr)
	}
	for heading, body := range map[string]string{"First": ssr[first:second], "Second": ssr[second:]} {
		for _, suffix := range []string{"one", "two"} {
			own := ">" + heading + " " + suffix + "</span>"
			otherHeading := map[string]string{"First": "Second", "Second": "First"}[heading]
			other := ">" + otherHeading + " " + suffix + "</span>"
			if !strings.Contains(body, own) || strings.Contains(body, other) {
				t.Errorf("Expected %s section to contain only its own paragraphs, got: %s", heading, body)
			}
		}
	}
}

func TestDynamicCompSSRStyleClassParity(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, filepath.Join(dir, "thing.pico"), `---
prop label = "x";
---

<h1 class="title">{label}</h1>

<style>
	.title {
		color: green;
	}
</style>
`)
	writeFixture(t, filepath.Join(dir, "page.pico"), `---
let comp = "thing";
---

<!DOCTYPE html>
<html>
<head></head>
<body>
	<main>
		<="./{comp}.pico" label={"hello"} />
	</main>
</body>
</html>
`)

	markup, _, style := RenderRoot(filepath.Join(dir, "page.pico"), map[string]any{})

	// Scoped class stamped on the SSR'd comp root.
	reSSR := regexp.MustCompile(`<h1[^>]*class="title (p-[A-Za-z0-9]+)"[^>]*p-comp-node="\./thing\.pico"`)
	m := reSSR.FindStringSubmatch(markup)
	if m == nil {
		t.Fatalf("Expected SSR comp root with scoped class, got: %s", markup)
	}
	scopedClass := m[1]

	// The registry source reuses the same scoped class, so markup the client
	// (re)inflates from it is styled by the same CSS rules as the SSR copy.
	regIdx := strings.Index(markup, `<template p-comp-src="./thing.pico">`)
	if regIdx == -1 {
		t.Fatalf("Expected registry entry, got: %s", markup)
	}
	registry := markup[regIdx:]
	if !strings.Contains(registry, `class="title `+scopedClass+`"`) {
		t.Errorf("Registry source should reuse SSR scoped class %s, got: %s", scopedClass, registry)
	}

	// Exactly one CSS rule, matching the shared scoped class (emitted once by
	// the registry render, not per SSR instance).
	rule := ".title." + scopedClass + "{color:green;}"
	if count := strings.Count(style, rule); count != 1 {
		t.Errorf("Expected exactly one %q rule, got %d in: %s", rule, count, style)
	}
}

func TestCompRegistryDoesNotLogUnresolvedPropAttributes(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, filepath.Join(dir, "components", "icon.pico"), `---
prop name;
---
<a href={`+"`/icons.svg#${name}`"+`}>Icon</a>
`)
	writeFixture(t, filepath.Join(dir, "page.pico"), `---
let icons = ["battery", "drop"];
---
<!DOCTYPE html>
<html><head></head><body>
{for let icon of icons}
<="./components/icon.pico" name={icon} />
{/for}
</body></html>
`)

	var logs bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
	}()

	markup, _, _ := RenderRoot(filepath.Join(dir, "page.pico"), map[string]any{})

	if strings.Contains(logs.String(), "Error evaluating JS expression") {
		t.Fatalf("expected the inert component registry not to log unresolved prop errors, got:\n%s", logs.String())
	}
	if !strings.Contains(markup, "p-attr:href=\"`/icons.svg#${name}`\"") {
		t.Fatalf("expected the registry's client binding, got:\n%s", markup)
	}
}

func TestDynamicCompSSRConditionalScope(t *testing.T) {
	tests := []struct {
		name         string
		contentTitle any
		explicitProp string
		wantText     string
		wantHidden   bool
	}{
		{name: "content fields prop", contentTitle: "From content", wantText: "From content"},
		{name: "explicit prop takes precedence", contentTitle: "From content", explicitProp: ` title={"From props"}`, wantText: "From props"},
		{name: "false condition stays hidden", contentTitle: "", wantHidden: true},
		{name: "missing condition stays hidden", wantHidden: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFixture(t, filepath.Join(dir, "section.pico"), `---
prop title;
---
{if title}
<h2 class="conditional-title">{title}</h2>
{/if}
`)
			writeFixture(t, filepath.Join(dir, "page.pico"), `---
prop content = {};
---
<html><head></head><body>
<="./section.pico"`+tt.explicitProp+` />
</body></html>
`)
			fields := map[string]any{}
			if tt.contentTitle != nil {
				fields["title"] = tt.contentTitle
			}
			props := map[string]any{"content": map[string]any{"fields": fields}}
			markup, _, _ := RenderRoot(filepath.Join(dir, "page.pico"), props)

			inlineEnd := strings.Index(markup, `<template p-comp-src=`)
			if inlineEnd == -1 {
				t.Fatalf("expected a component registry, got: %s", markup)
			}
			inline := markup[:inlineEnd]
			if !strings.Contains(inline, `p-show="title"`) {
				t.Fatalf("expected the client conditional binding, got: %s", inline)
			}
			if tt.wantHidden {
				if !strings.Contains(inline, `style="display: none;"`) {
					t.Fatalf("expected false SSR condition to stay hidden, got: %s", inline)
				}
				return
			}
			if strings.Contains(inline, `style="display: none;"`) {
				t.Fatalf("expected resolved SSR condition to be visible, got: %s", inline)
			}
			if !strings.Contains(inline, ">"+tt.wantText+"</h2>") {
				t.Fatalf("expected resolved prop text %q, got: %s", tt.wantText, inline)
			}
		})
	}
}

func TestDynamicCompSpreadPropsInExternalLoop(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, filepath.Join(dir, "raw.pico"), `---
prop content;
---
<span>{content | html}</span>
`)
	writeFixture(t, filepath.Join(dir, "section.pico"), `---
import RawHtml from "./raw.pico";
prop title = "Default title";
prop paragraphs = [];
prop subtitle = "Default subtitle";
---
<section>
<h2>{title}</h2>
<p>{subtitle}</p>
{for let paragraph of paragraphs}<p><RawHtml content={paragraph} /></p>{/for}
<span>{paragraphs.length}</span>
</section>
`)
	writeFixture(t, filepath.Join(dir, "page.pico"), `---
prop content;
---
<html><head></head><body>
{if content.fields.components}
{for let component of content.fields.components}
<="./section.pico" {...component?.fields} />
{/for}
{/if}
</body></html>
`)
	markup, _, _ := RenderRoot(filepath.Join(dir, "page.pico"), map[string]any{
		"content": map[string]any{"fields": map[string]any{"components": []any{
			map[string]any{"fields": map[string]any{"title": "First", "paragraphs": []any{"one", "two"}}},
			map[string]any{"fields": map[string]any{"title": "Second", "paragraphs": []any{"three"}}},
		}}},
	})
	inline := markup[:strings.Index(markup, `<template p-comp-src=`)]
	for _, title := range []string{"First", "Second"} {
		if count := strings.Count(inline, ">"+title+"</h2>"); count != 1 {
			t.Errorf("expected one SSR %s section, got %d: %s", title, count, inline)
		}
	}
}

func TestDynamicCompSpreadPropsAndDefaults(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, filepath.Join(dir, "section.pico"), `---
prop title = "Default title";
prop paragraphs = [];
prop subtitle = "Default subtitle";
---
<section>
<h2>{title}</h2>
<p>{subtitle}</p>
<span>{paragraphs.length}</span>
</section>
`)
	writeFixture(t, filepath.Join(dir, "page.pico"), `---
prop component;
prop missing;
---
<html><head></head><body>
<="./section.pico" {...component?.fields} title={"Explicit title"} />
<="./section.pico" {...missing?.fields} />
</body></html>
`)

	markup, _, _ := RenderRoot(filepath.Join(dir, "page.pico"), map[string]any{
		"component": map[string]any{"fields": map[string]any{
			"title":      "Spread title",
			"paragraphs": []any{"one", "two"},
		}},
	})
	inline := markup[:strings.Index(markup, `<template p-comp-src=`)]
	if !strings.Contains(inline, ">Explicit title</h2>") {
		t.Fatalf("expected explicit props to override spread fields, got: %s", inline)
	}
	if !strings.Contains(inline, ">2</span>") {
		t.Fatalf("expected spread array prop to render, got: %s", inline)
	}
	if !strings.Contains(inline, ">Default title</h2>") || !strings.Contains(inline, ">0</span>") {
		t.Fatalf("expected omitted props to use component defaults, got: %s", inline)
	}
	if strings.Count(inline, ">Default subtitle</p>") != 2 {
		t.Fatalf("expected omitted subtitle to use its default in both components, got: %s", inline)
	}
	if !strings.Contains(markup, `{...component?.fields};`) || !strings.Contains(markup, `{...missing?.fields};`) {
		t.Fatalf("expected spreads to remain live in client scopes, got: %s", markup)
	}
	if !strings.Contains(markup, `Object.prototype.hasOwnProperty.call(_p_target, &#39;paragraphs&#39;) ? paragraphs : [];`) {
		t.Fatalf("expected registry scopes to retain defaults supplied by the first spread, got: %s", markup)
	}
}

func TestStaticCompSpreadProps(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, filepath.Join(dir, "section.pico"), `---
prop title = "Default";
---
<h2>{title}</h2>
`)
	writeFixture(t, filepath.Join(dir, "page.pico"), `---
import Section from "./section.pico";
let fields = {title: "Spread"};
---
<Section {...fields} />
`)

	markup, _, _ := RenderRoot(filepath.Join(dir, "page.pico"), map[string]any{})
	if !strings.Contains(markup, ">Spread</h2>") || !strings.Contains(markup, `p-scope="{...fields};`) {
		t.Fatalf("expected static component spread in SSR and hydration, got: %s", markup)
	}
}
