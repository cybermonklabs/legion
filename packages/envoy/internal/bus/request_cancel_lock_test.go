package bus

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A request whose caller cancels while nats.go's connection lock is held answers the caller's
// cancellation without waiting for request-map cleanup. The silent responder proves the request
// was sent before HoldWriteLock takes the lock; that lock stays held until after the answer is
// checked. nats.go's RequestWithContext then waits for the lock to remove its reply entry, but
// RequestOnConnection must not wait for that callback to return.
func TestARequestOnConnectionAnswersCancellationWhileNatsLockIsHeld(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	responder := testnats.Connect(t, testnats.URL(t))
	const subject = "request.cancelled.with-connection-lock-held"
	arrived := make(chan struct{}, 1)
	if _, err := responder.Subscribe(subject, func(*nats.Msg) { arrived <- struct{}{} }); err != nil {
		t.Fatal(err)
	}
	if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	answers := make(chan error, 1)
	go func() {
		_, err := RequestOnConnection(ctx, client, func(callCtx context.Context) (*nats.Msg, error) {
			return conn.RequestWithContext(callCtx, subject, nil)
		})
		answers <- err
	}()
	testwait.Receive(t, "the request to reach its silent responder", arrived)
	thaw := hold.HoldWriteLock(t, conn)
	defer thaw()
	cancel()
	err := testwait.Receive(t, "RequestOnConnection to answer its caller's cancellation while nats.go's connection lock is held", answers)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("answered %v, want the caller's cancellation", err)
	}
}
