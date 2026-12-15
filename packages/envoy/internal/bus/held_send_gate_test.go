package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A request whose caller holds a lock across it (WithLockHeld) and whose publish has passed the
// held send's gate is never answered unsent: the bound before the publish, ConnLockWait, ends no
// wait once the publish may have gone out (heldSend). The row holds nats.go's connection lock from
// the seam that runs as the publish passes the gate (publishGateOpens), so the publish waits past
// that bound, on a connection that stays connected.
//   - Let go before ctx ends: the request gives no answer while the lock is held, then answers the
//     responder's answer, and one request reached the subject.
//   - ctx ends first: the request answers ctx's end, never the loss and never unsent.
//
// The control is a held send whose bound answers unsent whatever the gate says: it answers the
// loss, unsent, while the lock is held, and the first form fails.
func TestALockHeldRequestWhosePublishPassedTheGateIsNotAnsweredUnsent(t *testing.T) {
	// Not parallel: each answer has a wall-clock bound, ConnLockWait and heldMargin.
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	t.Cleanup(func() { client.publishGateOpens.Store(nil) })
	conn := client.Connection()
	subject, responder, counted := answeringSubject(t, "gate")

	arm := func() <-chan lockTake {
		taken := make(chan lockTake, 1)
		seam := takeLockOnce(hold, conn, taken)
		client.publishGateOpens.Store(&seam)
		return taken
	}

	t.Run("let_go_before_ctx", func(t *testing.T) {
		taken := arm()
		ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
		defer cancel()
		reply := make(chan *nats.Msg, 1)
		answer := make(chan error, 1)
		go func() {
			msg, err := client.requestConfirmed(WithLockHeld(ctx), subject, []byte("{}"))
			reply <- msg
			answer <- err
		}()
		take := receiveTake(t, taken, answer)
		noAnswerWhileHeld(t, take, "a request whose publish passed the gate", answer)
		take.release()
		if err := testwait.Receive(t, "the request whose publish passed the gate to answer once the lock was let go", answer); err != nil {
			t.Fatalf("the request whose publish passed the gate answered %v once the lock was let go, want the responder's answer", err)
		}
		if msg := <-reply; replyData(msg) != "answer" {
			t.Fatalf("the request whose publish passed the gate answered %q, want the responder's answer", replyData(msg))
		}
		if reached := requestsReached(t, conn, responder, counted); reached != 1 {
			t.Fatalf("%d request(s) reached the responder's subject, want the one whose publish passed the gate", reached)
		}
	})
	t.Run("ctx_ends_first", func(t *testing.T) {
		taken := arm()
		ctx, cancel := context.WithTimeout(context.Background(), heldBound)
		defer cancel()
		answer := make(chan error, 1)
		go func() {
			_, err := client.requestConfirmed(WithLockHeld(ctx), subject, []byte("{}"))
			answer <- err
		}()
		take := receiveTake(t, taken, answer)
		guard := time.NewTimer(time.Until(take.at.Add(heldBound + heldMargin)))
		defer guard.Stop()
		select {
		case err := <-answer:
			if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrRequestLostWithConnection) || RequestUnsent(err) ||
				errors.Is(err, ErrReconnecting) || errors.Is(err, ErrWindowEndedBeforePublish) {
				t.Errorf("the request whose publish passed the gate answered %v (unsent: %t) at its ctx's end, want ctx's end alone: not the loss, and not a class that says nothing was sent", err, RequestUnsent(err))
			}
		case <-guard.C:
			t.Fatalf("the request whose publish passed the gate gave no answer within %s of its ctx's end", heldMargin)
		}
		take.release()
	})
}
