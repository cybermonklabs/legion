package workkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func CommentMarkKind(input wirekit.CommentInput) docs.MarkKind {
	if input.Suggestion != nil {
		return docs.MarkSuggestion
	}
	return docs.MarkComment
}
