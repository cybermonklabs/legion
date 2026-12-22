package bus

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A publish that waits for NATS to reconnect is woken by the reconnect itself, and its wait loop
// passes a bounded number of times over a 2 s outage instead of polling the connection's status
// every few milliseconds. The wait reads the status again at each connection event and at every
// reconnectRecheck on the client's own clock (WithClock). The client's clock here never moves, so
// no recheck can fire: a publish that returns was woken by a connection event, the reconnect's, and
// its loop passed once for its first wait and at most once more for an event that woke it before
// the connection was connected. The row waits until the publish is in its wait before the server
// starts again, so a publish that ran only after the reconnect, and so never waited, cannot pass
// it. A 10 ms poll would pass some 300 times. The time from the reconnect to the publish's return
// is logged, not checked: it measures how soon a loaded runner schedules the publish's goroutine,
// not what woke it.
func TestAPublishWaitingForAReconnectWakesOnTheReconnect(t *testing.T) {
	t.Parallel()
	const outage = 2 * time.Second
	server, url := testnats.Start(t)
	held := clocktest.New(time.Now())
	client, err := Connect([]string{url}, answered(t, WithClock(held))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	client.mu.Lock()
	conn := client.Conn
	client.mu.Unlock()

	server.Stop(t)
	testwait.Until(t, "the client to read its connection lost once its server stopped (the last read is whether it still read connected)", func() (bool, bool) {
		connected := client.Connected()
		return connected, !connected
	})
	reconnected := conn.StatusChanged(nats.CONNECTED)
	waitsBefore := client.reconnectWaits.Load()

	type outcome struct {
		err error
		at  time.Time
	}
	published := make(chan outcome, 1)
	started := time.Now()
	go func() {
		item := contracts.Envelope{EventID: "evt-reconnect-wake", Topic: "notifications.role.reconnect-wake"}
		err := client.PublishCoreContext(context.Background(), item.Topic, item)
		published <- outcome{err: err, at: time.Now()}
	}()
	testwait.Until(t, "the publish to wait for the reconnect (the last read is how many times its wait loop passed)", func() (uint64, bool) {
		waits := client.reconnectWaits.Load() - waitsBefore
		return waits, waits > 0
	})
	time.Sleep(outage)
	server.Start(t)

	testwait.Receive(t, "the client to reconnect once its server started again", reconnected)
	reconnectedAt := time.Now()
	result := testwait.Receive(t, "the publish waiting through the reconnect to return", published)
	if result.err != nil {
		t.Fatalf("the publish waiting through the reconnect answered %v, want nil", result.err)
	}
	lag := result.at.Sub(reconnectedAt)
	waits := client.reconnectWaits.Load() - waitsBefore
	t.Logf("the publish returned %s after the reconnect; its wait loop passed %d times", lag, waits)
	if waits > 2 {
		t.Fatalf("the publish's wait loop passed %d times over %s of waiting with no recheck able to fire, want at most 2: its first wait and one connection event before the reconnect's", waits, result.at.Sub(started))
	}
}

// nats.go runs a connection's callbacks one after another on one goroutine, so a reconnect's event
// can wait behind a slow callback queued before it, here the disconnect's, held until the test
// ends. A publish waiting for the reconnect still returns once the connection is connected: its
// wait reads the connection's own status again every reconnectRecheck, with the event still queued.
// That re-read runs on the client's own clock (WithClock), a fake here: the row waits until the
// publish has armed the re-read on it, starts the server, finds the publish still waiting once the
// connection is back, requires the re-read to be the only timer of that clock due by its moment,
// and only then moves the clock there. The publish's bound (publishBound) runs on the
// publish-bound clock (publishBoundClock), a fake that stands still until the test's give-up
// (movedAtTheGiveUp), so the publish returns only at the re-read.
func TestAPublishWaitingForAReconnectWhoseEventIsDelayedStillReturns(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	start := time.Now()
	fake := clocktest.New(start)
	client, err := Connect([]string{url}, answered(t, WithClock(fake))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	client.publishBoundClock = movedAtTheGiveUp(t, clocktest.New(time.Now()))
	client.mu.Lock()
	conn := client.Conn
	client.mu.Unlock()
	release := make(chan struct{})
	disconnected := conn.Opts.DisconnectedErrCB
	conn.SetDisconnectErrHandler(func(nc *nats.Conn, err error) {
		<-release
		disconnected(nc, err)
	})
	// Runs before client.Close, so the held callback lets the close's own callbacks run.
	t.Cleanup(func() { close(release) })

	server.Stop(t)
	// The client's connected flag is moved by the connection's own callbacks (noteConnection), and
	// this row holds the disconnect's, so the outage is read from the connection itself: the flag
	// reads connected until the held callback runs, which is this row's point.
	testwait.Until(t, "the connection to read its outage once its server stopped (the last read is its status)", func() (nats.Status, bool) {
		status := conn.Status()
		return status, status != nats.CONNECTED
	})
	reconnected := conn.StatusChanged(nats.CONNECTED)
	published := make(chan error, 1)
	go func() {
		item := contracts.Envelope{EventID: "evt-reconnect-delayed", Topic: "notifications.role.reconnect-delayed"}
		published <- client.PublishCoreContext(context.Background(), item.Topic, item)
	}()
	recheck := start.Add(reconnectRecheck)
	fake.AwaitArmedAt(t, "the publish's re-read of its connection's status", recheck)
	server.Start(t)

	testwait.Receive(t, "the client to reconnect once its server started again", reconnected)
	requireNothingYet(t, published, "the publish waiting through the reconnect whose event was held")
	var due []time.Time
	for _, at := range fake.Armed() {
		if !at.After(recheck) {
			due = append(due, at)
		}
	}
	if len(due) != 1 || !due[0].Equal(recheck) {
		t.Fatalf("the client's clock holds %v due by the publish's re-read at %s, want that re-read alone", due, recheck)
	}
	fake.Set(recheck)
	if err := testwait.Receive(t, "the publish waiting through the reconnect whose event was held to return at its re-read", published); err != nil {
		t.Fatalf("the publish waiting through the reconnect answered %v, want nil", err)
	}
}
