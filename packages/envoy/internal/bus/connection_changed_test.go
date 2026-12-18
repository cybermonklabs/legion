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

// A publish that waits for NATS to reconnect is woken by the reconnect itself. The client's own
// clock, which the wait's re-read of the connection runs on (reconnectRecheck), stands still here,
// so nothing but a connection event can wake the wait: the publish returning once the connection
// is back says the reconnect's event woke it, however long the event took to reach it on a loaded
// machine. Its wait loop passes at most twice: once for the first wait, and once for a connection
// event that woke it before the connection was connected, the disconnect's own when it lands after
// the publish took its channel. A poll would pass some 200 times over the 2 s outage.
func TestAPublishWaitingForAReconnectWakesOnTheReconnect(t *testing.T) {
	t.Parallel()
	const outage = 2 * time.Second
	server, url := testnats.Start(t)
	// Never moved: the wait's recheck, which this clock runs, never ends within the row.
	still := clocktest.New(time.Now())
	client, err := Connect([]string{url}, WithClock(still))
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

	published := make(chan error, 1)
	go func() {
		item := contracts.Envelope{EventID: "evt-reconnect-wake", Topic: "notifications.role.reconnect-wake"}
		published <- client.PublishCoreContext(context.Background(), item.Topic, item)
	}()
	still.AwaitArmedAt(t, "the publish's recheck of the reconnecting connection, on the client's clock", still.Now().Add(reconnectRecheck))
	time.Sleep(outage)
	server.Start(t)

	testwait.Receive(t, "the client to reconnect once its server started again", reconnected)
	if err := testwait.Receive(t, "the publish waiting through the reconnect to return with its recheck held still", published); err != nil {
		t.Fatalf("the publish waiting through the reconnect answered %v, want nil", err)
	}
	waits := client.reconnectWaits.Load() - waitsBefore
	t.Logf("the publish's wait loop passed %d times", waits)
	if waits > 2 {
		t.Fatalf("the publish's wait loop passed %d times with its recheck held still, want at most 2", waits)
	}
}

// nats.go runs a connection's callbacks one after another on one goroutine, so a reconnect's event
// can wait behind a slow callback queued before it, here the disconnect's, held until the test
// ends. A publish waiting for the reconnect still returns once the connection is connected: its
// wait reads the connection's own status again every reconnectRecheck, with the event still queued.
func TestAPublishWaitingForAReconnectWhoseEventIsDelayedStillReturns(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	client, err := Connect([]string{url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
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
	server.Start(t)

	testwait.Receive(t, "the client to reconnect once its server started again", reconnected)
	reconnectedAt := time.Now()
	if err := testwait.Receive(t, "the publish waiting through the reconnect whose event was held to return", published); err != nil {
		t.Fatalf("the publish waiting through the reconnect answered %v, want nil", err)
	}
	if lag := time.Since(reconnectedAt); lag > reconnectRecheck+500*time.Millisecond {
		t.Fatalf("the publish returned %s after the reconnect, want within %s", lag, reconnectRecheck+500*time.Millisecond)
	}
}
