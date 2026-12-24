package bus

import (
	"github.com/nats-io/nats.go"
)

var natsgoClosedAnswer = nats.ErrConnectionClosed
<<<<<<< ours
||||||| base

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
=======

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
>>>>>>> theirs
