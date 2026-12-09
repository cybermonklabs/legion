package clocktest

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TimeoutsAtGiveUp keeps c's timestamps, timers, sleeps and backoffs, but arms WithTimeout
// contexts at the test's absolute wall-clock give-up. The parent context can still end them
// sooner. Bus-owned request limits and legacy JetStream MaxWait are not changed.
func TimeoutsAtGiveUp(t testing.TB, c clock.Clock) clock.Clock {
	return timeoutsAtGiveUp{Clock: c, arm: testwait.BoundArm(t)}
}

type timeoutsAtGiveUp struct {
	clock.Clock
	arm func(context.Context, time.Duration) (context.Context, context.CancelFunc)
}

func (c timeoutsAtGiveUp) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return c.arm(ctx, d)
}
