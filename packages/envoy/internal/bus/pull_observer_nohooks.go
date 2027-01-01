//go:build !testhooks && !envoy_observation_test

package bus

import "context"

type consumersPullObserver struct{}

type pullObserved struct{}

func (*SessionConsumers) pullObservedForTest(context.Context) pullObserved { return pullObserved{} }

func (*pullObserved) beforeRequestForTest(context.Context, string, string, uint64) {}

func (*pullObserved) afterRequestForTest(error) {}
