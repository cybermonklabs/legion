package pmdoc

import (
	"testing"
)

func TestAFencedBlockEndingAtTheDocumentsOwnWhitespaceLineHoldsNoneOfIt(t *testing.T) {
	t.Parallel()
	doc, err := ParseForWrite("  ~~~\nx\n ", nil)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	code := doc.Children[0]
	if code.Type != "code_block" {
		t.Fatalf("first block is %s, want code_block", code.Type)
	}
	if text := code.Children[0].Text; text != "x" {
		t.Errorf("code holds %q, want %q", text, "x")
	}
	rendered, err := Render(doc)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if want := "```\nx\n```\n"; rendered != want {
		t.Errorf("rendered %q, want %q", rendered, want)
	}
}

func TestCodesHeldLinesInATypedBlockSpaceNoItem(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown string }{
		{"a fenced block ending at the document's own whitespace line", "-\n\n- a\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n  ```\n  x\n\t"},
		{"indented code holding a whitespace line", "-\n\n- a\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n      code\n      \n  :::\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, reader := range blockMarkdownReaders() {
				doc, err := reader.parse(test.markdown)
				if err != nil {
					t.Fatalf("%s: %v, want it read", reader.name, err)
				}
				list := doc.Children[0]
				item := list.Children[1]
				if listSpread(item).Value() {
					t.Errorf("%s: the item holding the typed block reads spread, want it tight", reader.name)
				}
			}
		})
	}
}
