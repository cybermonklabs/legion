package pmdoc

import (
	"slices"
	"strings"
	"testing"
)

func TestACodeLanguageReadsBackFromItsMarkdownAsWritten(t *testing.T) {
	t.Parallel()
	code := func(language string) *Node {
		return &Node{Type: "doc", Children: []*Node{
			{Type: "code_block", Attrs: Attrs{BlockID: Some("c"), Core: CodeBlockAttrs{Language: Some(language)}}, Children: []*Node{{Type: "text", Text: "x"}}},
		}}
	}
	readBack := func(language string) (Attr[string], error) {
		markdown, err := Render(code(language))
		if err != nil {
			return Attr[string]{}, err
		}
		doc, err := Parse(markdown)
		if err != nil {
			return Attr[string]{}, err
		}
		return attrsOf[CodeBlockAttrs](doc.Children[0].Attrs.Core).Language, nil
	}
	for _, language := range []string{"go", "c++", `a\qb`, "a&bogus;b", "~x", "a`b", ""} {
		want := Some(language)
		if language == "" {
			want = Null[string]()
		}
		if got, err := readBack(language); err != nil || got != want {
			t.Errorf("the canonical Markdown of code in %q reads its language back as %#v (%v), want %#v", language, got, err, want)
		}
	}
	for _, language := range []string{" go", "go\t", "~a`b"} {
		if got, err := readBack(language); err == nil && got == Some(language) {
			t.Errorf("the canonical Markdown of code in %q reads its language back as written, want another", language)
		}
	}
}

func TestWriteBackKeepsCarriageReturnsInLinksAndImages(t *testing.T) {
	t.Parallel()
	linked := func(href string, title Attr[string]) *Node {
		return &Node{Type: "text", Text: "x", Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: title}}}}}
	}
	for _, test := range []struct {
		name     string
		inline   *Node
		place    func(inline *Node) string
		rendered string
	}{
		{
			name:   "a link title (titleSuffix)",
			inline: linked("u", Some("a\rb")),
			place:  func(inline *Node) string { return linkOf(inline.Marks).title },
		},
		{
			name:   "an image alt (imageAlt)",
			inline: &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("u"), Alt: Some("a\rb"), Title: Null[string]()}}},
			place:  func(inline *Node) string { return attrsOf[ImageAttrs](inline.Attrs.Core).Alt.Value() },
		},
		{
			name:     "an image alt with a bracket (imageAlt's written form)",
			inline:   &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("u"), Alt: Some("a].\rb"), Title: Null[string]()}}},
			place:    func(inline *Node) string { return attrsOf[ImageAttrs](inline.Attrs.Core).Alt.Value() },
			rendered: "![a\\].&#13;b](u)\n",
		},
		{
			name:   "an image alt with a backslash before the carriage return (imageAlt's fallback)",
			inline: &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("u"), Alt: Some("a\\\rb"), Title: Null[string]()}}},
			place:  func(inline *Node) string { return attrsOf[ImageAttrs](inline.Attrs.Core).Alt.Value() },
		},
		{
			name:   "a link destination after a backslash (escapeDestination)",
			inline: linked("a\\\rb", Null[string]()),
			place:  func(inline *Node) string { return linkOf(inline.Marks).href },
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			want := test.place(test.inline)
			placed := func(read *Node) (string, bool) {
				if len(read.Children) != 1 || len(read.Children[0].Children) != 1 || read.Children[0].Children[0].Type != test.inline.Type {
					return "", false
				}
				return test.place(read.Children[0].Children[0]), true
			}
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Attrs: Attrs{BlockID: Some("p")}, Children: []*Node{test.inline}}}}
			markdown := mustRender(t, doc)
			if test.rendered != "" && markdown != test.rendered {
				t.Errorf("Render() = %q, want %q", markdown, test.rendered)
			}
			written, err := ParseForWrite(markdown, nil)
			if err != nil {
				t.Fatalf("ParseForWrite(%q) = %v", markdown, err)
			}
			if got, ok := placed(written); !ok || got != want {
				t.Errorf("ParseForWrite(%q) reads back %q (as one %s: %v), want %q", markdown, got, test.inline.Type, ok, want)
			}
		})
	}
}

func TestWriteBackKeepsABackslashBeforeWhiteSpaceInAFootnoteLabel(t *testing.T) {
	t.Parallel()
	paragraph := func(id string, children ...*Node) *Node {
		return &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(id)}, Children: children}
	}
	alone := func(definition *Node) *Node { return definition }
	inItem := func(definition *Node) *Node {
		item := &Node{
			Type:     "list_item",
			Attrs:    Attrs{BlockID: Some("i"), Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(true)}},
			Children: []*Node{paragraph("i-p"), definition},
		}
		return &Node{Type: "bullet_list", Attrs: Attrs{BlockID: Some("l"), Core: BulletListAttrs{Spread: Some(true)}}, Children: []*Node{item}}
	}
	for _, test := range []struct {
		name, label string
		place       func(definition *Node) *Node
		laterLine   bool
	}{
		{"a backslash before a space (escapeFootnoteLabel)", "a\\ b", alone, false},
		{"a backslash before a carriage return (escapeFootnoteLabel)", "a\\\rb", alone, false},
		{"a backslash before a space, defined on a later line (escapeFootnoteLabel)", "a\\ b", inItem, true},
		{"a backslash before a carriage return, defined on a later line (escapeFootnoteLabel)", "a\\\rb", inItem, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			label := FootnoteAttrs{Label: Some(test.label)}
			reference := &Node{Type: "footnote_reference", Attrs: Attrs{Core: label}}
			definition := &Node{Type: "footnote_definition", Attrs: Attrs{BlockID: Some("d"), Core: label}, Children: []*Node{
				paragraph("d-p", &Node{Type: "text", Text: "d"}),
			}}
			doc := &Node{Type: "doc", Children: []*Node{paragraph("p", &Node{Type: "text", Text: "x"}, reference), test.place(definition)}}
			want := []string{test.label, test.label}
			markdown := mustRender(t, doc)
			if later := strings.Contains(markdown, "]:\n"); later != test.laterLine {
				t.Fatalf("Render() = %q opens the definition on the line after its marker: %v, want %v", markdown, later, test.laterLine)
			}
			written, err := ParseForWrite(markdown, nil)
			if err != nil {
				t.Fatalf("ParseForWrite(%q) = %v", markdown, err)
			}
			if got := footnoteLabelsInDocument(written); !slices.Equal(got, want) {
				t.Errorf("ParseForWrite(%q) reads back the labels %q, want %q", markdown, got, want)
			}
		})
	}
}
