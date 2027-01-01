package bus_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

const connectedAnswerWithin = 100 * time.Millisecond

// The delivery lease and /healthz call Connected while nats.go can hold its lock for the
// duration of a reconnect. Waiting for that lock would stall lease renewal and health replies.
//
//nolint:paralleltest // each Connected read must answer within connectedAnswerWithin, a wall-clock bound.
func TestConnectedAnswersWhileAReconnectDialHangs(t *testing.T) {
	_, uri := startNATS(t)
	hold := testnats.StartHandshakeHold(t, uri)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	if !client.Connected() {
		t.Fatal("the client reads disconnected over a healthy link")
	}

	conn := client.Connection()
	defer hold.Release()
	hold.HoldReconnectUntilEnded(t, conn)

	var connected bool
	var took time.Duration
	hold.AnswersWithinAttempt(t, conn, "Connected", func() error {
		read := time.Now()
		connected = client.Connected()
		took = time.Since(read)
		return nil
	})
	if took > connectedAnswerWithin {
		t.Fatalf("Connected took %s while nats.go held the connection's lock, want it within %s", took, connectedAnswerWithin)
	}
	if connected {
		t.Fatal("the client reads connected while its connection is reconnecting")
	}

	hold.Release()
	waitFor(t, "the client to read connected again once its link is back", client.Connected)
}
