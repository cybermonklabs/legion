package main

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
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
