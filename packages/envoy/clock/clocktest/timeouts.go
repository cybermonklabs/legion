package clocktest

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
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
