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

func TestAConnectionsLifeCheckRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	t.Cleanup(func() { fake.Advance(2 * lifeCheckEvery) })
	client := testServerClient(t, WithClock(fake))
	life := lifeOf(client.Connection())
	checked := make(chan struct{}, 4)
	hook := func() { checked <- struct{}{} }
	life.checkRead.Store(&hook)
	end := start.Add(lifeCheckEvery)
	standJustBefore(t, fake, end, "the life check's first period")
	requireNothingYet(t, checked, "a check of the connection's life")
	fake.Set(end)
	testwait.Receive(t, "the life check once its first period ended", checked)
	fake.AwaitArmedAt(t, "the life check's next period, armed once its check returned", end.Add(lifeCheckEvery))
}
