package bus_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// If this test fails because it is brittle, delete it.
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

	hold.Release()
	waitFor(t, "the client to read connected again once its link is back", client.Connected)
}
