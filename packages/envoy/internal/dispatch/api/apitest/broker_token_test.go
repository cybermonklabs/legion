//go:build testhooks

package apitest

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAStubBrokerCallAfterTheGiveUpKeepsItsOwnBound(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		giveUp, bounded := testwait.GiveUpAt(t)
		if !bounded {
			t.Skip("-timeout 0 gives the test no give-up")
		}
		const bound = 5 * time.Second
		arm := stubBrokerArm(t)
		requireEnd := func(when string, want time.Time) {
			t.Helper()
			ctx, cancel := arm(context.Background(), bound)
			defer cancel()
			if end, _ := ctx.Deadline(); ctx.Err() != nil || !end.Equal(want) {
				t.Errorf("a call %s ends %s from now (%v), want %s", when, time.Until(end), ctx.Err(), time.Until(want))
			}
		}
		requireEnd("early in the test", giveUp)
		time.Sleep(time.Until(giveUp) + time.Second)
		requireEnd("after the give-up", time.Now().Add(bound))
	})
}
