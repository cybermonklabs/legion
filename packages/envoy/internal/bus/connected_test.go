package bus_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// connectedAnswerWithin is how long Connected may take while nats.go holds its connection's lock.
// The answer is the load of one atomic, so this is scheduling alone, and the callers it stands for
// are its readers - /healthz, the keeper's pass and dispatch/outbox's lease checks.
const connectedAnswerWithin = 100 * time.Millisecond

// nats.go holds its connection's lock across every reconnect dial and the connect init that
// follows it, up to the connect timeout each time, so a hub that accepts the connection and never
// answers holds that lock for seconds on end. Connected must answer through it: its readers -
// /healthz, the keeper's pass and dispatch/outbox's lease checks - read it on their own loops, so a
// read that waits for the dial stalls them with it.
func TestConnectedAnswersWhileAReconnectDialHangs(t *testing.T) {
	// Not parallel: each Connected read must answer within connectedAnswerWithin (100 ms), a
	// wall-clock bound.
	_, uri := startNATS(t)
	proxy := startRelayProxy(t, uri)
	client, err := bus.ConnectOwningStream([]string{proxy.url()}, bus.Answered(t, bus.WithName(t.Name()), bus.WithReconnectWait(bus.ShortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	if !client.Connected() {
		t.Fatal("the client reads disconnected over a healthy link")
	}

	// Every connection from here is held before the proxy dials the server, so the reconnect
	// reaches no INFO and hangs with the connection's lock held.
	proxy.hold()
	proxy.drop()
	awaitHeldConnectionLock(t, proxy, client.Conn)

	read := time.Now()
	connected := client.Connected()
	if took := time.Since(read); took > connectedAnswerWithin {
		t.Fatalf("Connected took %s while nats.go held the connection's lock, want it within %s", took, connectedAnswerWithin)
	}
	if connected {
		t.Fatal("the client reads connected while its connection is reconnecting")
	}

	// The reconnect that lands is what puts the answer back: a flag the callbacks stopped keeping
	// current would leave the client reading disconnected for the rest of its life.
	proxy.open()
	waitFor(t, "the client to read connected again once its link is back", client.Connected)
}

// awaitHeldConnectionLock returns once nats.go holds conn's connection lock across a reconnect dial
// that hangs (doReconnect, processConnectInit): the proxy has reported the dial it holds (held),
// which nats.go makes with that lock taken and keeps it through, and the lock reads taken
// (testnats.AwaitLockHeld). Both are states the row reads, through the shared wait.
func awaitHeldConnectionLock(t *testing.T, proxy *relayProxy, conn *natsgo.Conn) {
	t.Helper()
	testwait.Receive(t, "the proxy to hold the reconnect's dial", proxy.held)
	testnats.AwaitLockHeld(t, conn)
}
