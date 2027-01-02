package workkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func BelowHiddenIssues(ctx context.Context, q store.Queryer, named string) (map[string]bool, error) {
	defer sightkit.AuthTimeOf(ctx).Span()()
	descendants, err := refs.IssueDescendantRows(ctx, q, named)
	if err != nil || len(descendants) == 0 {
		return nil, err
	}
	read := StatusChangeRead{Named: RuleIssue{Key: named}, Descendants: descendants}
	hidden, err := sightkit.HiddenIssueKeys(ctx, q, read.Walked())
	if err != nil {
		return nil, err
	}
	return read.LeftOut(func(key string) bool { return hidden[key] }), nil
}
