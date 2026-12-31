//go:build !testhooks

package core

import "context"

type resultsTestHooks struct{}

func (*resultsTestHooks) afterResultsPrefetch() {}

func (*resultsTestHooks) beforeResultsReadThrough(context.Context, string, string) {}

func (*resultsTestHooks) beforeResultsClaim(context.Context, string, string) {}

func (*resultsTestHooks) afterResultsClaim(context.Context, string, string) {}

func (*resultsTestHooks) afterResultsStore(context.Context, string, string, error) {}

func (*resultsTestHooks) beforeStoredHeadsRead(ctx context.Context, _, _ string) context.Context {
	return ctx
}

func (*resultsTestHooks) beforeResultsLearningWait(context.Context, string) {}

func (*resultsTestHooks) afterNamedBasisHeadsRead(err error) error { return err }
