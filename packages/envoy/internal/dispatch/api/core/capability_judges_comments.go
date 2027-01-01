package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

func CommentMarkKind(input CommentInput) docs.MarkKind {
	if input.Suggestion != nil {
		return docs.MarkSuggestion
	}
	return docs.MarkComment
}
