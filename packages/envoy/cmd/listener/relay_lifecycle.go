package main

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

func listenerDeadlineWaitArm(name, value string) func(context.Context, time.Duration) (context.Context, context.CancelFunc) {
	if value == "" {
		return nil
	}
	giveUp, err := clock.ParseDeadline(value)
	if err != nil {
		panic("main." + name + ": " + err.Error())
	}
	return func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
		return giveUp.WithTimeout(clock.Real(), ctx, bound)
	}
}

func listenerRelaySocketCheckContext(value string) func() (context.Context, context.CancelFunc) {
	arm := listenerDeadlineWaitArm("relaySocketCheckWaitBuild", value)
	if arm == nil {
		return relaySocketDefaultCheckContext
	}
	return func() (context.Context, context.CancelFunc) {
		return arm(context.Background(), relaySocketCheckWait)
	}
}

func relaySocketDefaultCheckContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), relaySocketCheckWait)
}
