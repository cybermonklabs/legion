package bus

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// heldClientKinds are the two kinds of client a caller can hold a lock across: the session
// consumers' (withLossAtOnce), every request of which is made under a lock, and the listener's main
// client, whose caller marks the context of each call it makes under a lock (WithLockHeld). held is
// the context such a caller makes its requests under.
var heldClientKinds = []struct {
	name    string
	options []ConnectOption
	held    func(context.Context) context.Context
}{
	{"session consumers' client", []ConnectOption{withLossAtOnce()}, func(ctx context.Context) context.Context { return ctx }},
	{"main client", nil, WithLockHeld},
}

// A close answer read while nats.go is in a reconnect's handshake is named the loss within
// ConnLockWait, on either kind of client a caller can hold a lock across: closedUnder reads the
// connection's state on a goroutine of its own and waits for it at most ConnLockWait, where that
// read waits for nats.go's connection lock, which the handshake holds. The drain holds nats.go's
// report of the drop (reportTaken), so the request's life is still current and closedUnder reads
// the connection, as it does for an answer read in the drain's lag after a drop. The gate holds the
// request's own end at the loss (WithLifeEndGateForTest), so the watch names nothing and the answer is
// closedUnder's. The row decides by order: the answer must come while the handshake is still held.
//
// The control is closedUnder reading nats.go's IsConnected and Stats on its caller's goroutine: no
// answer comes while the handshake is held, and each case fails at the test's give-up.
func TestACloseAnswerDuringAHeldHandshakeAnswersAtOnce(t *testing.T) {
	t.Parallel()
	for _, kind := range heldClientKinds {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			gate := newLifeEndHold()
			client, hold := proxiedClient(t, append([]ConnectOption{WithLifeEndGateForTest(gate.gate)}, kind.options...)...)
			t.Cleanup(gate.release)
			conn := client.Connection()
			reported := make(chan struct{})
			report := sync.OnceFunc(func() { close(reported) })
			release := make(chan struct{})
			endLife := sync.OnceFunc(func() { close(release) })
			t.Cleanup(endLife)
			holdLifeEnd := func() { report(); <-release }
			lifeOf(conn).reportTaken.Store(&holdLifeEnd)
			ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
			defer cancel()
			_, finish := client.bindRequest(kind.held(ctx))
			awaitHeld(t, hold.Hold())
			testwait.Receive(t, "the drain to take nats.go's report of the drop", reported)
			if life := followedLife(conn); life == nil || !lifeCurrent(life) {
				t.Fatal("the life of the dropped connection has ended: closedUnder reads nothing of the connection, and the row proves nothing")
			}
			answered := make(chan error, 1)
			go func() { answered <- finish(natsgoClosedAnswer) }()
			err := testwait.Receive(t, "the close answer read during the held handshake (a read that waits for nats.go's connection lock, which the handshake holds, gives none)", answered)
			if !errors.Is(err, ErrRequestLostWithConnection) {
				t.Fatalf("the close answer read during the held handshake answered %v, want ErrRequestLostWithConnection", err)
			}
			select {
			case <-hold.Ended():
				t.Fatal("the close answer came only once the held handshake had ended")
			default:
			}
		})
	}
}
