package pico

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestHTMLModifierSSRPreservesMixedContentOrder(t *testing.T) {
	tests := []struct {
		name    string
		markup  string
		content string
		want    string
	}{
		{
			name:    "text before and after elements",
			markup:  "<h1>Meet Lora 01 {heading | html} in the wild.</h1>",
			content: "Pro.<br><em>Offline by nature.</em>",
			want:    ">Meet Lora 01 Pro.<br/><em>Offline by nature.</em> in the wild.</h1>",
		},
		{
			name:    "multiple elements without surrounding text",
			markup:  "<h1>{heading | html}</h1>",
			content: "Lora 01 Pro.<br><em>Offline by nature.</em>",
			want:    ">Lora 01 Pro.<br/><em>Offline by nature.</em></h1>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "page.pico")
			page := "---\nprop heading;\n---\n" + tt.markup
			if err := os.WriteFile(path, []byte(page), 0644); err != nil {
				t.Fatal(err)
			}

			markup, _, _ := RenderRoot(path, map[string]any{"heading": tt.content})
			// Scoped classes vary by render; they don't affect child ordering.
			markup = regexp.MustCompile(` class="p-[^"]+"`).ReplaceAllString(markup, "")
			if !strings.Contains(markup, tt.want) {
				t.Fatalf("SSR mixed content is out of order\nwant fragment: %s\ngot: %s", tt.want, markup)
			}
		})
	}
}

func TestHTMLModifierSSRWithoutPattr(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "page.pico")
	page := "---\nprop content;\n---\n<div>{content | html}</div>"
	if err := os.WriteFile(path, []byte(page), 0644); err != nil {
		t.Fatal(err)
	}

	markup, _, _ := RenderRoot(path, map[string]any{
		"content": `Read <a href="/about">about us</a>.`,
	}, true)
	if !strings.Contains(markup, `Read <a href="/about"`) ||
		!strings.Contains(markup, `>about us</a>.`) {
		t.Fatalf("HTML modifier was not rendered without Pattr: %s", markup)
	}
	if strings.Contains(markup, "p-html") {
		t.Fatalf("HTML modifier emitted a Pattr attribute when Pattr was disabled: %s", markup)
	}
}

func TestExpressionModifiersSSRInsideLoop(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "page.pico")
	page := `---
prop sections;
---
{for let section of sections}<div class="paragraphs">{section.paragraphs | html("p", "a", "br")}</div><p>{section.summary | trim(8)}</p>{/for}`
	if err := os.WriteFile(path, []byte(page), 0644); err != nil {
		t.Fatal(err)
	}

	markup, _, _ := RenderRoot(path, map[string]any{
		"sections": []map[string]any{{
			"paragraphs": `<p>Read <a href="/about">about us</a>.<br><em>Remove this emphasis.</em></p>`,
			"summary":    "A long summary",
		}},
	})
	if !strings.Contains(markup, `Read <a href="/about"`) || !strings.Contains(markup, "<br") ||
		strings.Contains(markup, "<em>") || !strings.Contains(markup, "Remove this emphasis.") {
		t.Fatalf("HTML modifier or allow list was not applied inside loop: %s", markup)
	}
	if !strings.Contains(markup, "A long s...") {
		t.Fatalf("trim modifier was not applied inside loop: %s", markup)
	}
	if !strings.Contains(markup, `p-html:allow.p.a.br="section.paragraphs"`) ||
		!strings.Contains(markup, `p-text:trim.8="section.summary"`) {
		t.Fatalf("Loop modifier hydration attributes were not preserved: %s", markup)
	}
}

func TestHTMLLogicalORFallbackSSR(t *testing.T) {
	tests := []struct {
		name  string
		title string
		want  string
	}{
		{name: "uses supplied value", title: "Our services", want: "Our services"},
		{name: "uses fallback for empty value", title: "", want: "Untitled"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "page.pico")
			page := "---\nprop title;\n---\n<h2>{title || 'Untitled'}</h2>"
			if err := os.WriteFile(path, []byte(page), 0644); err != nil {
				t.Fatal(err)
			}

			markup, _, _ := RenderRoot(path, map[string]any{"title": tt.title})
			if !strings.Contains(markup, "<h2") || !strings.Contains(markup, ">"+tt.want+"</h2>") {
				t.Fatalf("logical OR fallback was not rendered: want %q in %s", tt.want, markup)
			}
			if !strings.Contains(markup, `p-text="title || &#39;Untitled&#39;"`) {
				t.Fatalf("hydration expression was not preserved: %s", markup)
			}
		})
	}
}
