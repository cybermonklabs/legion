package clocktest

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
