package mergebot

import (
	"context"
	"strings"
)

type windowCIServingKey struct{}

func withWindowCIServing(ctx context.Context, event bool) context.Context {
	return context.WithValue(ctx, windowCIServingKey{}, event)
}

// WindowCIServingOf is whether the merge bot's read of a pull request that ctx carries read its head
// in the event serving mode, and ok false where ctx carries no such read.
func WindowCIServingOf(ctx context.Context) (event, ok bool) {
	event, ok = ctx.Value(windowCIServingKey{}).(bool)
	return event, ok
}

type windowCheckFailuresKey struct{}

type windowCheckFailures struct {
	repo, head string
	names      []string
}

// WithWindowCheckFailures carries the failures the window read from its current CI view.
func WithWindowCheckFailures(ctx context.Context, repo, head string, names []string) context.Context {
	return context.WithValue(ctx, windowCheckFailuresKey{}, windowCheckFailures{repo, head, names})
}

// WindowCheckFailuresAt reads those failures only at the matching repository and head.
func WindowCheckFailuresAt(ctx context.Context, repo, head string) []string {
	failures, _ := ctx.Value(windowCheckFailuresKey{}).(windowCheckFailures)
	if failures.head != head || !strings.EqualFold(failures.repo, repo) {
		return nil
	}
	return failures.names
}
