//go:build !testhooks

package core

import (
	"context"
)

type resultsTestHooks struct{}

func (*resultsTestHooks) AfterResultsPrefetch() {}

func (*resultsTestHooks) BeforeResultsReadThrough(context.Context, string, string) {}

func (*resultsTestHooks) BeforeResultsClaim(context.Context, string, string) {}

func (*resultsTestHooks) AfterResultsClaim(context.Context, string, string) {}

func (*resultsTestHooks) AfterResultsStore(context.Context, string, string, error) {}

func (*resultsTestHooks) BeforeStoredHeadsRead(ctx context.Context, _, _ string) context.Context {
	return ctx
}

func (*resultsTestHooks) beforeResultsLearningWait(context.Context, string) {}

func (*resultsTestHooks) AfterNamedBasisHeadsRead(err error) error { return err }

type resultsReadTestHooks struct{}

func (*resultsReadTestHooks) beforeTake(context.Context, chan struct{}) {}
