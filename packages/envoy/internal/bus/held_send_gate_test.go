package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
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
		seam := takeLockOnce(t, hold, conn, taken)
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

// A held send whose caller shut its gate publishes nothing, however late its publish comes: the
// publish passes the gate first and answers errSendShut when the caller has shut it (heldSend),
// so a caller told that nothing was sent is never contradicted by a send that goes out after it.
//
// The row drives heldSend itself, as the inbox rows do: it holds the send before its publish, ends
// the caller's wait, which shuts the gate, and only then lets the publish run. The publish must
// answer errSendShut, and nothing must reach the subject.
//
// The control is the gate's own compare-and-swap removed from the publish: the publish then
// reaches the subject, which the row's count reads, after its caller answered that nothing was
// sent.
func TestAHeldSendPublishesNothingOnceItsCallerShutTheGate(t *testing.T) {
	t.Parallel()
	client, _ := proxiedClient(t, withLossAtOnce())
	conn := client.Connection()
	subject, responder, counted := answeringSubject(t, "shut-gate")
	release, published := make(chan struct{}), make(chan error, 1)
	send := client.startHeldSend(conn,
		func() (*nats.Subscription, error) { return conn.SubscribeSync(conn.NewInbox()) },
		func(publish func(*nats.Msg) error) error {
			<-release
			err := publish(&nats.Msg{Subject: subject, Data: []byte("sent")})
			published <- err
			return err
		})

	watched, cancel := context.WithCancel(context.Background())
	cancel()
	if _, answered, unsent := send.wait(watched); answered || !unsent {
		t.Fatalf("the caller's wait answered %t (unsent %t), want it left before the publish, with nothing sent", answered, unsent)
	}
	close(release)
	if err := testwait.Receive(t, "the publish of the send whose gate its caller shut", published); !errors.Is(err, errSendShut) {
		t.Fatalf("the publish of a send whose gate its caller shut answered %v, want it to publish nothing", err)
	}
	if reached := requestsReached(t, conn, responder, counted); reached != 0 {
		t.Fatalf("%d message(s) reached the subject of a send whose caller was told nothing was sent", reached)
	}
}

// A request whose caller holds a lock across it and cancels it before its publish answers that
// cancel as the window's end before the publish, as the same request with no lock held answers it
// (publishConfirmed's window check): the answer carries context.Canceled and
// ErrWindowEndedBeforePublish, and names no reconnect and no loss. A listener's handover reads a
// cancel that names a reconnect as a read the bus left unanswered, and reports at Error the
// shutdown it should keep quiet (cmd/listener's
// TestAHandoverReportsAHolderReadThatFailedAndNotOneItsShutdownCancelled).
//
// The row holds the held send's sender before its publish (beforeConfirmedPublish), cancels the
// request's context, and reads the caller's answer while the sender is still held, so the caller's
// own wait is what answers.
//
// On the commit before this fix the caller named the end a wait for a reconnecting connection
// (reconnectWaitEnded), so the answer matched ErrReconnecting, and the row fails there. That answer
// came only when the caller's wait read the cancel before the sender's window check did, which is
// why the listener's row failed in one CI run of two on the same commit.
func TestALockHeldRequestCancelledBeforeItsPublishAnswersTheWindowsEnd(t *testing.T) {
	t.Parallel()
	client, _ := proxiedClient(t)
	conn := client.Connection()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	begins := func(requestCtx context.Context) {
		if requestCtx.Value(rowCallKey{}) == nil {
			return
		}
		close(entered)
		<-release
	}
	client.beforeConfirmedPublish.Store(&begins)
	t.Cleanup(func() { client.beforeConfirmedPublish.Store(nil) })

	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), rowCallKey{}, true))
	defer cancel()
	answer := make(chan error, 1)
	go func() {
		_, err := client.RequestCore(WithLockHeld(ctx), fmt.Sprintf("held-send.cancelled.%d", time.Now().UnixNano()), conn.NewInbox(), nil)
		answer <- err
	}()
	testwait.Receive(t, "the held send's publish to begin", entered)
	cancel()
	err := testwait.Receive(t, "the cancelled request's answer while its sender is held", answer)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrWindowEndedBeforePublish) ||
		errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("a request made under its caller's lock and cancelled before its publish answered %v, want the window's end before the publish carrying context.Canceled, naming no reconnect and no loss", err)
	}
	letGo()
}
