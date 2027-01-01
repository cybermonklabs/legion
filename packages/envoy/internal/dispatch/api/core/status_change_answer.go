package core

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func BelowHiddenIssues(ctx context.Context, q store.Queryer, named string) (map[string]bool, error) {
	defer AuthTimeOf(ctx).Span()()
	descendants, err := refs.IssueDescendantRows(ctx, q, named)
	if err != nil || len(descendants) == 0 {
		return nil, err
	}
	read := StatusChangeRead{Named: RuleIssue{Key: named}, Descendants: descendants}
	hidden, err := HiddenIssueKeys(ctx, q, read.Walked())
	if err != nil {
		return nil, err
	}
	return read.LeftOut(func(key string) bool { return hidden[key] }), nil
}
