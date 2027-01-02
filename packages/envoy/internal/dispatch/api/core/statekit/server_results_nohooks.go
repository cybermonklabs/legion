//go:build !testhooks

package statekit

import (
	"context"
)

type ResultsTestHooks struct{}

func (*ResultsTestHooks) AfterResultsPrefetch() {}

func (*ResultsTestHooks) BeforeResultsReadThrough(context.Context, string, string) {}

func (*ResultsTestHooks) BeforeResultsClaim(context.Context, string, string) {}

func (*ResultsTestHooks) AfterResultsClaim(context.Context, string, string) {}

func (*ResultsTestHooks) AfterResultsStore(context.Context, string, string, error) {}

func (*ResultsTestHooks) BeforeStoredHeadsRead(ctx context.Context, _, _ string) context.Context {
	return ctx
}

func (*ResultsTestHooks) BeforeResultsLearningWait(context.Context, string) {}

type resultsReadTestHooks struct{}

func (*resultsReadTestHooks) beforeTake(context.Context, chan struct{}) {}
