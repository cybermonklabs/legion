package bus

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// waitForNatsStatus waits until nats.go's own status of conn satisfies want, reading it as any
// caller does, under nats.go's lock.
func waitForNatsStatus(t *testing.T, conn *nats.Conn, what string, want func(nats.Status) bool) {
	t.Helper()
	testwait.Until(t, "nats.go's status of the connection to be "+what, func() (nats.Status, bool) {
		status := conn.Status()
		return status, want(status)
	})
}

// natsgoClosedAnswer is the answer nats.go gives a request its connection's close or forced
// reconnect cut off (clearPendingRequestCalls closes the request's reply channel).
var natsgoClosedAnswer = nats.ErrConnectionClosed

// A request that a forced reconnect cut off is lost however late its answer is read. The keeper of
// a service's token reconnects with ForceReconnect to present a new token (natscred), which answers
// every pending request nats.ErrConnectionClosed and reconnects in place; a request whose answer is
// read only once the connection is connected again, and before the end of its life reached it,
// reads the connection connected. Its life began at nats.go's reconnect count then (requestLife),
// the forced reconnect counted one more before it reported the connection connected, and
// closedUnder reads the count, so the answer is ErrRequestLostWithConnection.
//
// The order is made certain: the gate holds the life's end (withLifeEndGate) until the row has read
// the answer, and the row reads it only once nats.go reads the connection connected again.
//
// The control is this row with closedUnder not comparing the reconnect count: the answer is
// nats.go's "connection closed".
func TestARequestAForcedReconnectCutOffIsLostOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	gate := newLifeEndHold()
	client, err := Connect([]string{testnats.URL(t)}, answered(t, withLifeEndGate(gate.gate))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(gate.release)
	// No shared wait: the parent of ownWait, the request's own deadline before the shared give-up.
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

// The same answer read while the connection is still connected and has not reconnected since the
// request's life began is a handle's of a connection the client replaced, and stays nats.go's: a
// caller reads it as lasting rather than retrying it for ever.
//
// The control is this row with every close answer read as lost: it fails.
func TestACloseAnswerInTheRequestsOwnRunStaysNatsGos(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{testnats.URL(t)}, answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	// No shared wait: the parent of ownWait, the request's own deadline before the shared give-up.
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	_, finish := client.bindRequest(ctx)
	if got := finish(natsgoClosedAnswer); errors.Is(got, ErrRequestLostWithConnection) || !errors.Is(got, nats.ErrConnectionClosed) {
		t.Fatalf("a close answer read with the reconnect count unchanged answered %v, want nats.go's %v", got, natsgoClosedAnswer)
	}
}
