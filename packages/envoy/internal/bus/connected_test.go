package bus_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// nats.go holds its connection's lock across every reconnect dial and the connect init that
// follows it, up to the connect timeout each time, so a hub that accepts the connection and never
// answers holds that lock for seconds on end. Connected must answer through it: its readers -
// /healthz, the keeper's pass and dispatch/outbox's lease checks - read it on their own loops, so a
// read that waits for the dial stalls them with it. The hold keeps the reconnect's handshake under
// a connect timeout of the test's own (HoldReconnectUntilEnded), so that attempt holds nats.go's
// lock until the row ends it, and Connected must answer within that one attempt
// (AnswersWithinAttempt): a read that waited for the lock would answer only once the attempt ended.
func TestConnectedAnswersWhileAReconnectDialHangs(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	hold := testnats.StartHandshakeHold(t, uri)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.Answered(t, bus.WithName(t.Name()))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	if !client.Connected() {
		t.Fatal("the client reads disconnected over a healthy link")
	}

	conn := client.Connection()
	hold.HoldReconnectUntilEnded(t, conn)
	var connected bool
	hold.AnswersWithinAttempt(t, conn, "Connected", func() error {
		connected = client.Connected()
		return nil
	})
	if connected {
		t.Fatal("the client reads connected while its connection is reconnecting")
	}

	// The reconnect that lands is what puts the answer back: a flag the callbacks stopped keeping
	// current would leave the client reading disconnected for the rest of its life.
	hold.Release()
	waitFor(t, "the client to read connected again once its link is back", client.Connected)
}
