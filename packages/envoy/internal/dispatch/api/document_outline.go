package api

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// outlineText is what a description of a text read says ?outline=true adds.
const outlineText = "?outline=true carries outline, each top-level heading of that markdown in document order as the editor's " +
	"parser reads it: its level, 1 to 6, its words, with no Markdown of their own, and from and to, the UTF-8 byte " +
	"range of the heading in the markdown served, its line or, for a heading underlined with = or -, both of its " +
	"lines. A heading inside a list, a quote, a directive or any other container is not listed, and markdown with " +
	"no top-level heading carries the empty list. A request without it carries no outline member."

// outlineHeading is one top-level heading of a document's markdown, as the editor's parser reads
// it (pmdoc.ReadSyntax): Level is its depth, 1 to 6, Words its text with no Markdown of its own
// (pmdoc.SyntaxText), and From and To the UTF-8 byte range of the heading in the markdown answered
// beside it, its line or, for a heading underlined with = or -, both of its lines. A reader that
// cuts the markdown into sections cuts it at these ranges and reads no Markdown grammar itself.
type outlineHeading struct {
	Level int    `json:"level"`
	Words string `json:"words"`
	From  int    `json:"from"`
	To    int    `json:"to"`
}

// documentOutline is markdown's top-level headings in document order (outlineHeading), and the
// empty list, never nil, for markdown with none. A heading inside a container is no top-level
// heading, since a section a reader cuts at it would end inside that container. The Markdown
// engine's error, and a heading it answered with no level or no place in markdown, are returned,
// never an outline with a heading left out, so no reader cuts a section short.
func documentOutline(markdown string) ([]outlineHeading, error) {
	root, err := pmdoc.ReadSyntax(markdown)
	if err != nil {
		return nil, err
	}
	outline := []outlineHeading{}
	for index := range root.Children {
		node := &root.Children[index]
		if node.Type != "heading" {
			continue
		}
		if node.Depth == nil || node.From < 0 || node.To < node.From || node.To > len(markdown) {
			return nil, fmt.Errorf("the Markdown engine answered top-level block %d, a heading, with no level or no place in the markdown", index)
		}
		outline = append(outline, outlineHeading{Level: *node.Depth, Words: pmdoc.SyntaxText(node), From: node.From, To: node.To})
	}
	return outline, nil
}
