//go:build !testhooks && !envoy_observation_test

package main

import "context"

func withRunOrigin(ctx context.Context, _ *relayRecord, _ *relayRun) context.Context { return ctx }

func beforeCheckWaitDelete(context.Context) {}

func beforeDurableReadWait(context.Context, func() bool) {}
