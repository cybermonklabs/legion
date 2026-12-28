package workflow

import (
	"context"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/record"
)

type stopJoinedAfterKey struct{}

type stopJoinedAfter struct {
	issue string
	keys  map[string]bool
}

// WithStopJoinedAfter carries the descendants of issue that took their place beneath it after the
// move that stops it: Dispatch's log of each holds, after that move, its creation or a change of its
// parent, or it stands beneath one that does. Dispatch's stop reached the tree as it stood when the
// move committed, so none of them is a recipient. The stop this fact applies to issue leaves each as
// it stands, however this daemon's records place it now.
func WithStopJoinedAfter(ctx context.Context, issue string, keys []string) context.Context {
	joined := make(map[string]bool, len(keys))
	for _, key := range keys {
		joined[key] = true
	}
	return context.WithValue(ctx, stopJoinedAfterKey{}, stopJoinedAfter{issue: issue, keys: joined})
}

func stopLeavesJoined(ctx context.Context, named string, issues []record.Issue) []record.Issue {
	joined, ok := ctx.Value(stopJoinedAfterKey{}).(stopJoinedAfter)
	if !ok || joined.issue != named || len(joined.keys) == 0 {
		return issues
	}
	return slices.DeleteFunc(slices.Clone(issues), func(issue record.Issue) bool { return joined.keys[issue.Key] })
}

func stopJoinedKeys(ctx context.Context, named string) map[string]bool {
	keys := map[string]bool{}
	if joined, ok := ctx.Value(stopJoinedAfterKey{}).(stopJoinedAfter); ok && joined.issue == named {
		for key := range joined.keys {
			keys[key] = true
		}
	}
	return keys
}
