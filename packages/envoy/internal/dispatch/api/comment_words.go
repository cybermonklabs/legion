package api

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A comment Dispatch writes itself, such as the comment of a status change's step, is built as a
// tree of the editor's document and written by pmdoc's writer (writtenComment). No Markdown is put
// together by hand, so a name it quotes is escaped as the writer escapes any text: a caller named
// `jane_doe` is written `jane\_doe` and reads back as that name.

// commentWords is the inline content of one paragraph of such a comment: its plain texts and code
// spans in order, a code span being a text with the inlineCode mark.
type commentWords []*pmdoc.Node

// text is words with text after them; an empty text adds nothing.
func (words commentWords) text(text string) commentWords {
	if text == "" {
		return words
	}
	return append(words, &pmdoc.Node{Type: "text", Text: text})
}

// code is words with a code span of text after them; an empty text adds nothing.
func (words commentWords) code(text string) commentWords {
	if text == "" {
		return words
	}
	return append(words, &pmdoc.Node{Type: "text", Text: text, Marks: []pmdoc.Mark{{Type: "inlineCode"}}})
}

// units is the UTF-16 length of the characters words hold. The writer writes each of them, so a
// written paragraph of words is at least this long.
func (words commentWords) units() int {
	units := 0
	for _, node := range words {
		units += itemblocks.Units16(node.Text)
	}
	return units
}

// paragraph is a paragraph holding words.
func (words commentWords) paragraph() *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: words}
}

// bulletList is a tight bullet list with one item for each of items, a paragraph of its words.
func bulletList(items []commentWords) *pmdoc.Node {
	itemAttrs := pmdoc.Attrs{Core: pmdoc.ListItemAttrs{Label: pmdoc.Some("•"), ListType: pmdoc.Some("bullet"), Spread: pmdoc.Some(false)}}
	list := &pmdoc.Node{
		Type:     "bullet_list",
		Attrs:    pmdoc.Attrs{Core: pmdoc.BulletListAttrs{Spread: pmdoc.Some(false)}},
		Children: make([]*pmdoc.Node, 0, len(items)),
	}
	for _, words := range items {
		list.Children = append(list.Children, &pmdoc.Node{Type: "list_item", Attrs: itemAttrs, Children: []*pmdoc.Node{words.paragraph()}})
	}
	return list
}

// writtenComment is the body of a comment of blocks as pmdoc's writer writes it, less the line
// feed that ends the writing. An error is the writer's.
func writtenComment(blocks ...*pmdoc.Node) (string, error) {
	written, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: blocks})
	if err != nil {
		return "", fmt.Errorf("write a comment of Dispatch's: %w", err)
	}
	return strings.TrimSuffix(written, "\n"), nil
}
