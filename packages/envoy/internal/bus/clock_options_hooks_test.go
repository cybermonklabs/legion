//go:build testhooks

package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestASendsRecheckOfAReconnectingConnectionRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	passes := make(chan struct{}, 8)
	client, server := ownServerClient(t, WithClock(fake), WithReconnectWaitTick(func() { passes <- struct{}{} }))
	cutUntilDisconnected(t, client, server)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	waited := runCall(func() (struct{}, error) { return struct{}{}, client.ensureConnWithContext(ctx) })
	testwait.Receive(t, "the send's first pass of its wait for the reconnect", passes)
	end := start.Add(reconnectRecheck)
	standJustBefore(t, fake, end, "the wait's recheck")
	requireNothingYet(t, passes, "a second pass of the wait")
	fake.Set(end)
	testwait.Receive(t, "the wait's second pass, once its recheck ended", passes)
	cancel()
	if _, err := waited.await(t, "the wait to end once the row cancelled it"); !errors.Is(err, ErrReconnecting) {
		t.Fatalf("the wait ended with %v, want ErrReconnecting", err)
	}
}
