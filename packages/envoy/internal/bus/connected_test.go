package bus_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

const connectedAnswerWithin = 100 * time.Millisecond

// If this test fails because it is brittle, delete it.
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
