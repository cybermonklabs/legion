//go:build testhooks

package bus

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func waitForNatsStatus(t *testing.T, conn *nats.Conn, what string, want func(nats.Status) bool) {
	t.Helper()
	testwait.Until(t, "nats.go's status of the connection to be "+what, func() (nats.Status, bool) {
		status := conn.Status()
		return status, want(status)
	})
}

var natsgoClosedAnswer = nats.ErrConnectionClosed

func TestARequestAForcedReconnectCutOffIsLostOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	gate := newLifeEndHold()
	client, err := Connect([]string{testnats.URL(t)}, withLifeEndGate(gate.gate))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(gate.release)
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	_, finish := client.bindRequest(ctx)
	conn := client.Connection()
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("force a reconnect: %v", err)
	}
	testwait.Receive(t, "the forced reconnect to reach the end of the request's life", gate.held)
	waitForNatsStatus(t, conn, "connected again after the forced reconnect", func(s nats.Status) bool { return s == nats.CONNECTED })
	got := finish(natsgoClosedAnswer)
	gate.release()
	if !errors.Is(got, ErrRequestLostWithConnection) {
		t.Fatalf("a request a forced reconnect answered %v, read once the connection was connected again and before its life ended, answered %v, want ErrRequestLostWithConnection", natsgoClosedAnswer, got)
	}
}
