package pico

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Issue #26: a boolean attribute set from an expression is written as
// disabled="false" when the value is false, which browsers treat as disabled.
// A false value should leave the attribute out, and a true value should write
// the name alone. aria-* and data-* attributes keep their "true"/"false" text.
func TestBooleanAttributeExpressions(t *testing.T) {
	tests := []struct {
		name     string
		template string
		want     []string
		notWant  []string
	}{
		{
			name:     "false value drops disabled",
			template: "---\nlet key = 'abc';\n---\n<button disabled={!key}>Send</button>",
			want:     []string{"<button"},
			notWant:  []string{" disabled"},
		},
		{
			name:     "true value writes disabled alone",
			template: "---\nlet key = '';\n---\n<button disabled={!key}>Send</button>",
			want:     []string{`disabled=""`},
			notWant:  []string{`disabled="true"`},
		},
		{
			name:     "truthy non-boolean value writes checked alone",
			template: "---\nlet key = 'abc';\n---\n<input checked={key}>",
			want:     []string{`checked=""`},
			notWant:  []string{`checked="abc"`},
		},
		{
			name:     "zero drops selected",
			template: "---\nlet n = 0;\n---\n<select><option selected={n}>o</option></select>",
			notWant:  []string{" selected"},
		},
		{
			name:     "aria and data attributes keep false",
			template: "---\nlet off = false;\n---\n<div aria-disabled={off} data-x={off}></div>",
			want:     []string{`aria-disabled="false"`, `data-x="false"`},
		},
		{
			name:     "inside a loop",
			template: "---\nlet items = [{on: true}, {on: false}];\n---\n{for let it of items}<input checked={it.on}>{/for}",
			want:     []string{`checked=""`},
			notWant:  []string{`checked="false"`, `checked="true"`},
		},
	}
	for _, tt := range tests {
		for _, noPattr := range []bool{true, false} {
			dir := t.TempDir()
			path := filepath.Join(dir, "page.pico")
			if err := os.WriteFile(path, []byte(tt.template), 0644); err != nil {
				t.Fatal(err)
			}
			html, _, _ := RenderRoot(path, map[string]any{}, noPattr)
			for _, want := range tt.want {
				if !strings.Contains(html, want) {
					t.Errorf("%s (noPattr=%v): want %q in\n%s", tt.name, noPattr, want, html)
				}
			}
			for _, notWant := range tt.notWant {
				if strings.Contains(html, notWant) {
					t.Errorf("%s (noPattr=%v): did not want %q in\n%s", tt.name, noPattr, notWant, html)
				}
			}
		}
	}
}
