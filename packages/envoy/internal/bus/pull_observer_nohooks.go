//go:build !testhooks && !envoy_observation_test

package bus

import "context"

// WithPullOrigin is ctx: a build with no pull observer has nothing that reads origin.
func WithPullOrigin(ctx context.Context, _ PullOrigin) context.Context { return ctx }

type consumersPullObserver struct{}

type pullObserved struct{}

func (*SessionConsumers) pullObservedForTest(context.Context) pullObserved { return pullObserved{} }

func (*pullObserved) beforeRequestForTest(context.Context, string, string, uint64) {}

func (*pullObserved) afterRequestForTest(error) {}
