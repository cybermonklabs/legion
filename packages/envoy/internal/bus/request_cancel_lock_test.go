//go:build testhooks

package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARequestOnConnectionAnswersCancellationWhileNatsLockIsHeld(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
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
	err := testwait.Receive(t, "RequestOnConnection to answer its caller's cancellation while nats.go's connection lock is held", answers)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("answered %v, want the caller's cancellation", err)
	}
}

func TestARetainedCoreRequestsReplyCleanupKeepsItsOwnerUntilTheUnsubscribeReturns(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	responder := testnats.Connect(t, testnats.URL(t))
	const subject = "request.cleanup.retained-until-unsubscribe"
	arrived := make(chan struct{}, 1)
	if _, err := responder.Subscribe(subject, func(*nats.Msg) { arrived <- struct{}{} }); err != nil {
		t.Fatal(err)
	}
	if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	waiting := make(chan struct{}, 1)
	replyWait := func() { waiting <- struct{}{} }
	client.replyWaitBegins.Store(&replyWait)
	t.Cleanup(func() { client.replyWaitBegins.Store(nil) })
	before := conn.NumSubscriptions()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	var owner duty.Work
	answer := make(chan error, 1)
	returned := make(chan struct{})
	if !owner.Go(func() {
		defer close(returned)
		RetainRequests(ctx, func(ctx context.Context) {
			_, err := client.RequestCore(ctx, subject, conn.NewInbox(), nil)
			answer <- err
		})
	}) {
		t.Fatal("the fresh owner refused its request invocation")
	}
	t.Cleanup(func() {
		cancel()
		owner.Stop()
		testwait.ReceiveInCleanup(t, "the retained request to return after cleanup releases the lock", returned)
		_, idle := callExitClose(t, owner.Wait)
		testwait.ReceiveInCleanup(t, "the request owner to finish after cleanup releases the lock", idle)
	})
	testwait.Receive(t, "the request to reach its silent responder", arrived)
	testwait.Receive(t, "the request to wait for its reply", waiting)
	thaw := hold.HoldWriteLock(t, conn)
	defer thaw()
	cancel()
	if err := testwait.Receive(t, "RequestCore to answer its caller's cancellation while nats.go's connection lock is held", answer); !errors.Is(err, context.Canceled) {
		t.Fatalf("answered %v, want the caller's cancellation", err)
	}
	owner.Stop()
	_, waited := callExitClose(t, owner.Wait)
	if _, idle := testwait.Within(waited, time.Second); idle {
		t.Fatal("the canonical owner Wait returned while the request's reply cleanup still waited for nats.go's connection lock to unsubscribe its inbox")
	}
	select {
	case <-returned:
		t.Fatal("the retained request invocation returned while its reply cleanup still waited for nats.go's connection lock")
	default:
	}
	testnats.RequireLockHeld(t, conn)
	thaw()
	testwait.Receive(t, "the retained request invocation to return once its reply cleanup could take the lock", returned)
	testwait.Receive(t, "the canonical owner Wait to return once the retained reply cleanup returned", waited)
	untilSubscriptions(t, conn, before, "the request's reply inbox to be unsubscribed once the lock was released")
}
