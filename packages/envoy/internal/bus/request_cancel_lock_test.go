package bus

import (
	"context"
	"errors"
	"testing"
	"time"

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
	// Not parallel: the answer has the wall-clock bound heldBound plus heldMargin.
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	responder := testnats.Connect(t, testnats.URL(t))
	const subject = "request.cancelled.with-connection-lock-held"
	arrived := make(chan struct{}, 1)
	if _, err := responder.Subscribe(subject, func(*nats.Msg) { arrived <- struct{}{} }); err != nil {
		t.Fatal(err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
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
	// This span is the answer bound under test, as in the held-handshake rows: cleanup that
	// waits for nats.go's connection lock cannot answer before thaw, which is deferred.
	select {
	case err := <-answers:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("answered %v, want the caller's cancellation", err)
		}
	case <-time.After(heldBound + heldMargin):
		t.Fatal("RequestOnConnection did not answer its caller's cancellation while nats.go's connection lock was held")
	}
}
