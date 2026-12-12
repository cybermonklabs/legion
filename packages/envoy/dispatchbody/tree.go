package dispatchbody

import "strings"

// Node is a ProseMirror node a client asks Dispatch's serializer to write (POST
// /api/v2/markdown-writes). Dispatch validates the whole tree against its schema before writing
// Markdown; this shape alone validates nothing.
type Node struct {
	Type    string         `json:"type"`
	Attrs   map[string]any `json:"attrs,omitempty"`
	Text    string         `json:"text,omitempty"`
	Marks   []Mark         `json:"marks,omitempty"`
	Content []Node         `json:"content,omitempty"`
}

// Mark is an inline mark of a client-built document tree.
type Mark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

// PlainText is the text of n's text nodes, each textblock's on a line of its own, with no markup:
// the words a reader of the document reads, for a caller that looks for words in a tree it built.
func (n Node) PlainText() string {
	var text strings.Builder
	n.writeText(&text)
	return text.String()
}

func (n Node) writeText(text *strings.Builder) {
	if n.Type == "text" {
		text.WriteString(n.Text)
		return
	}
	textblock := false
	for _, child := range n.Content {
		child.writeText(text)
		textblock = textblock || child.Type == "text"
	}
	if textblock || n.Type == "code_block" {
		text.WriteString("\n")
	}
}
