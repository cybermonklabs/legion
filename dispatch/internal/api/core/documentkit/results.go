package documentkit

import (
	"log/slog"

	"slices"
	"strings"

	"github.com/cybermonklabs/legion/dispatch/internal/docs"

	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"

	"github.com/cybermonklabs/legion/dispatch/internal/text"
)

func blockWords(node *pmdoc.Node) []string {
	var words []string
	pmdoc.Walk(node, func(child *pmdoc.Node) bool {
		if child.Type == "text" && child.Text != "" {
			words = append(words, strings.Fields(child.Text)...)
		}
		return true
	})
	return words
}

func checkText(node *pmdoc.Node) string {
	return strings.Join(blockWords(node), " ")
}

func requirementText(node *pmdoc.Node) string {
	return strings.Join(slices.DeleteFunc(blockWords(node), holdsURL), " ")
}

func holdsURL(word string) bool {
	if !holdsLink(word) {
		return false
	}
	const scheme = "dispatch://"
	if strings.Trim(word, "\"'()[]{}<>`,.;!?") == scheme {
		return false
	}
	at := 0
	for _, span := range text.DispatchSpans(word) {
		if holdsLink(word[at:span[0]]) || holdsLink(word[span[0]+len(scheme):span[1]]) {
			return true
		}
		at = span[1]
	}
	return holdsLink(word[at:])
}

func holdsLink(word string) bool {
	return strings.Contains(word, "://")
}

func blockContent(node *pmdoc.Node) string {
	if len(node.Children) == 0 {
		return ""
	}
	markdown, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: node.Children})
	if err != nil {
		slog.Warn("dispatch: render a typed block's content for its tree", "type", node.Type, "block", node.ID(), "error", docs.LoggedError(err))
		return ""
	}
	return markdown
}
