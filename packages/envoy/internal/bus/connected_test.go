package bus_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

const connectedAnswerWithin = 100 * time.Millisecond

// nats.go holds its connection's lock across every reconnect dial and the connect init that
// follows it, up to the connect timeout each time, so a hub that accepts the connection and never
// answers holds that lock for seconds on end. Connected must answer through it: its readers -
// /healthz, the keeper's pass and dispatch/outbox's lease checks - read it on their own loops, so a
// read that waits for the dial stalls them with it.
//
//nolint:paralleltest // each Connected read must answer within connectedAnswerWithin (100 ms), a wall-clock bound.
func TestConnectedAnswersWhileAReconnectDialHangs(t *testing.T) {
	_, uri := startNATS(t)
	proxy := startRelayProxy(t, uri)
	client, err := bus.ConnectOwningStream([]string{proxy.url()}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	if !client.Connected() {
		t.Fatal("the client reads disconnected over a healthy link")
	}

	proxy.hold()
	proxy.drop()
	awaitHeldConnectionLock(t, client.Conn)

	read := time.Now()
	connected := client.Connected()
	if took := time.Since(read); took > connectedAnswerWithin {
		t.Fatalf("Connected took %s while nats.go held the connection's lock, want it within %s", took, connectedAnswerWithin)
	}
	if connected {
		t.Fatal("the client reads connected while its connection is reconnecting")
	}

	proxy.open()
	waitFor(t, "the client to read connected again once its link is back", client.Connected)
}

func awaitHeldConnectionLock(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = conn.Status()
		}()
		select {
		case <-done:
			time.Sleep(10 * time.Millisecond)
		case <-time.After(connectedAnswerWithin):
			return
		}
	}
	t.Fatal("nats.go never held the connection's lock across a hanging reconnect dial")
}
