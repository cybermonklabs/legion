package documentkit

import (
	"log/slog"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func VerificationDocumentSQL(columns, issue, slug string) string {
	return `select ` + columns +
		RoleDocumentFrom("artifacts", docs.ArtifactDeletionJoin, issue, model.ArtifactRoleVerification) + `
		and (` + slug + ` = '' or slug = ` + slug + `)` + RoleHolderFirst
}

func blockWords(node *pmdoc.Node) string {
	var words []string
	pmdoc.Walk(node, func(child *pmdoc.Node) bool {
		if child.Type != "text" || child.Text == "" {
			return true
		}
		for _, word := range strings.Fields(child.Text) {
			if holdsURL(word) {
				continue
			}
			words = append(words, word)
		}
		return true
	})
	return strings.Join(words, " ")
}

func holdsURL(word string) bool {
	if !core.HoldsLink(word) {
		return false
	}
	const scheme = "dispatch://"
	if strings.Trim(word, "\"'()[]{}<>`,.;!?") == scheme {
		return false
	}
	at := 0
	for _, span := range text.DispatchSpans(word) {
		if core.HoldsLink(word[at:span[0]]) || core.HoldsLink(word[span[0]+len(scheme):span[1]]) {
			return true
		}
		at = span[1]
	}
	return core.HoldsLink(word[at:])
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
