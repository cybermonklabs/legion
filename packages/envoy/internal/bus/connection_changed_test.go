package bus

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A publish that waits for NATS to reconnect is woken by the reconnect itself, and its wait loop
// passes once for each connection event rather than polling the connection's status. The wait reads
// the status again at each connection event (ConnectionChanged) and at least every
// reconnectRecheck, a timer of the client's clock (WithClock): here a fake the row never moves,
// which holds every client timer, while no retry of the constructor waits on it, whichever clock
// holds that retry (ownRetryingClient runs Connect through ConnectLettingRetries), so the recheck
// never fires and only an event can wake the wait. The publish's own bound (publishBound) is on
// that fake too, so it cannot end the publish however long the reconnect takes.
//
// The row stops its server and waits for the client's disconnect hook, so the disconnect's own
// event is behind it (cutUntilDisconnected), then publishes on a goroutine of its own. Once the
// publish's wait has armed its recheck on the fake, so it waits (the row's wait for that arm reads
// the publish's end too, so a publish that returned first fails the row at once and prints its
// answer: awaitArmedWhileRunning), and while it has not returned, the row starts the server again;
// the client redials shortReconnectWait apart (WithReconnectWait), and no verdict reads how long
// that took. Once nats.go reads the connection as connected, the publish returns nil with the fake
// still where it began: the reconnect's event woke it, not its recheck.
// Its wait loop passed once (reconnectWaits): no connection event comes between the disconnect and
// the reconnect, and the reconnect's event finds the connection connected, so a second pass would
// be one no event made.
//
// The negative controls: a wait that does not take the connection event, only its recheck, never
// returns while the fake stands, and the wait for the publish gives up, naming it; a wait that also
// reads the status at a pace of its own on the wall clock passes once more at each beat of that pace
// through the outage, from its first pass through the server's start and nats.go's next redial, and
// its count is past one.
func TestAPublishWaitingForAReconnectWakesOnTheReconnect(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	client, server := ownRetryingClient(t, WithClock(fake), WithReconnectWait(shortReconnectWait))
	conn := client.Connection()

	cutUntilDisconnected(t, client, server)
	reconnected := conn.StatusChanged(nats.CONNECTED)
	waitsBefore := client.reconnectWaits.Load()
	published := runCall(func() (struct{}, error) {
		item := contracts.Envelope{EventID: "evt-reconnect-wake", Topic: "notifications.role.reconnect-wake"}
		return struct{}{}, client.PublishCoreContext(context.Background(), item.Topic, item)
	})
	awaitArmedWhileRunning(t, fake, start.Add(reconnectRecheck), "the publish's recheck of the connection, armed as its wait for the reconnect blocks", published)
	if published.ended() {
		t.Fatalf("the publish returned %v before its server started again, want it waiting for the reconnect", published.err)
	}
	server.Start(t)

	testwait.Receive(t, "the client to reconnect once its server started again", reconnected)
	if _, err := published.await(t, "the publish waiting through the reconnect to return on the reconnect's event, with its recheck on the fake the row never moves"); err != nil {
		t.Fatalf("the publish waiting through the reconnect answered %v, want nil", err)
	}
	if waits := client.reconnectWaits.Load() - waitsBefore; waits != 1 {
		t.Fatalf("the publish's wait loop passed %d times through the outage, want 1: no connection event came between the disconnect and the reconnect, and its recheck never fired", waits)
	}
}

// nats.go runs a connection's callbacks one after another on one goroutine, so a reconnect's event
// can wait behind a slow callback queued before it, here the disconnect's, held until the test
// ends. A publish waiting for the reconnect still returns once the connection is connected: its
// wait reads the connection's own status again every reconnectRecheck, with the event still queued.
// The recheck is a timer of the client's clock (WithClock), a fake the row moves itself (which
// holds every client timer, while no retry of the constructor waits on it, whichever clock holds
// that retry, since ownRetryingClient connects through ConnectLettingRetries).
//
// The row holds the disconnect's callback, so neither the disconnect's event nor the reconnect's
// reaches the client, stops its server and publishes on a goroutine of its own. Once the publish's
// wait has armed its recheck on the fake (the row's wait for that arm reads the publish's end too,
// so a publish that returned first fails the row at once and prints its answer:
// awaitArmedWhileRunning), the row starts the server again (the client redials shortReconnectWait
// apart, WithReconnectWait, and no verdict reads how long that took) and waits until nats.go reads
// the connection as connected. The publish is still waiting while the fake stands just before the
// recheck's end, and returns nil once the fake reaches it (endsOnlyAt). The publish's own bound
// (publishBound) is on the fake as well, past the recheck, so nothing else can end it.
//
// The control: when the publish has returned the client has still not heard of the reconnect (its
// reconnect hooks, which run only after nats.go has run the reconnect's callback, have not run), so
// the event was still held behind the disconnect's. The negative control is a wait without its
// recheck: it does not return when the fake reaches the recheck's end, and the wait for it gives
// up, naming it.
func TestAPublishWaitingForAReconnectWhoseEventIsDelayedStillReturns(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	client, server := ownRetryingClient(t, WithClock(fake), WithReconnectWait(shortReconnectWait))
	conn := client.Connection()
	release := make(chan struct{})
	disconnected := conn.Opts.DisconnectedErrCB
	conn.SetDisconnectErrHandler(func(nc *nats.Conn, err error) {
		<-release
		disconnected(nc, err)
	})
	// Runs before the client closes, so the held callback lets the close's own callbacks run.
	t.Cleanup(func() { close(release) })
	heard := heardReconnects(client)

	server.Stop(t)
	testwait.Until(t, "the client to read its connection lost once its server stopped (the last read is whether it still read connected)", func() (bool, bool) {
		connected := client.Connected()
		return connected, !connected
	})
	reconnected := conn.StatusChanged(nats.CONNECTED)
	published := runCall(func() (struct{}, error) {
		item := contracts.Envelope{EventID: "evt-reconnect-delayed", Topic: "notifications.role.reconnect-delayed"}
		return struct{}{}, client.PublishCoreContext(context.Background(), item.Topic, item)
	})
	recheck := start.Add(reconnectRecheck)
	awaitArmedWhileRunning(t, fake, recheck, "the publish's recheck of the connection, armed as its wait for the reconnect blocks", published)
	server.Start(t)

	testwait.Receive(t, "the client to reconnect once its server started again", reconnected)
	endsOnlyAt(t, fake, recheck, "the publish's recheck of the connection", published.done)
	if err := published.err; err != nil {
		t.Fatalf("the publish waiting through the reconnect whose event was held answered %v, want nil", err)
	}
	select {
	case <-heard:
		t.Fatal("control: the client heard of the reconnect before the publish returned, so its event was not held behind the disconnect's callback")
	default:
	}
}
