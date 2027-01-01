package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func CommentMarkKind(input CommentInput) docs.MarkKind {
	if input.Suggestion != nil {
		return docs.MarkSuggestion
	}
	return docs.MarkComment
}
