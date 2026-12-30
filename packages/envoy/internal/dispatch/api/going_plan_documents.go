package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	goingSuggestionChanged = "kept; the text it changes was edited after the run"
	goingSuggestionGone    = "kept; the text it changes is gone"
)

func goingKeptSuggestion(comment model.Comment) string {
	switch {
	case comment.Suggestion != nil && comment.Suggestion.Accepted != nil:
		return "kept; the suggestion was accepted"
	case comment.DeletedAt != nil:
		return "kept; the suggestion was deleted"
	case comment.Resolved:
		return "kept; the suggestion was already resolved"
	case comment.Anchor == nil || comment.Anchor.Orphaned:
		return goingSuggestionGone
	default:
		return "kept; the suggestion is no longer the run's change"
	}
}
