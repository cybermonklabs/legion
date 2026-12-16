package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/goroutinetest"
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
// The row cancels the request's context as its send begins (beforeRequestSend), once its watch is
// taken and before its held send starts, so that context has ended before the caller's wait starts
// its bound before the publish, ConnLockWait: the wait's first read finds the end ready and the
// bound's timer not yet fired, so the bound is not what ends the wait, however slow the runner.
// The answer must be the same whichever side reads the end:
//   - sender_held: the sender is held before its publish (beforeConfirmedPublish) until the caller
//     has answered, so the caller's own wait answers;
//   - sender_free: the sender runs on, and its own window check reads the end too.
//
// The control is the caller naming the end a wait for a reconnecting connection
// (reconnectWaitEnded): the answer then matches ErrReconnecting, and sender_held fails.
func TestALockHeldRequestCancelledBeforeItsPublishAnswersTheWindowsEnd(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name string
		hold bool
	}{{name: "sender_held", hold: true}, {name: "sender_free"}} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			var beforeSend atomic.Pointer[func()]
			client, _ := proxiedClient(t, withBeforeRequestSend(func() {
				if hook := beforeSend.Swap(nil); hook != nil {
					(*hook)()
				}
			}))
			conn := client.Connection()
			release := make(chan struct{})
			var once sync.Once
			letGo := func() { once.Do(func() { close(release) }) }
			t.Cleanup(letGo)
			if form.hold {
				begins := func(requestCtx context.Context) {
					if requestCtx.Value(rowCallKey{}) != nil {
						<-release
					}
				}
				client.beforeConfirmedPublish.Store(&begins)
				t.Cleanup(func() { client.beforeConfirmedPublish.Store(nil) })
			}

			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), rowCallKey{}, true))
			defer cancel()
			cancelAtSend := func() { cancel() }
			beforeSend.Store(&cancelAtSend)
			answer := make(chan error, 1)
			go func() {
				_, err := client.RequestCore(WithLockHeld(ctx), fmt.Sprintf("held-send.cancelled.%d", time.Now().UnixNano()), conn.NewInbox(), nil)
				answer <- err
			}()
			err := testwait.Receive(t, "the request cancelled as its send began to answer", answer)
			if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrWindowEndedBeforePublish) ||
				errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) {
				t.Fatalf("a request made under its caller's lock and cancelled before its publish answered %v, want the window's end before the publish carrying context.Canceled, naming no reconnect and no loss", err)
			}
			letGo()
		})
	}
}

// A held send whose caller's wait the connection's loss ends before its publish, while the
// request's ctx still runs, answers the loss, unsent, and publishes nothing: the loss shuts the
// gate before the publish, as the bound before the publish does (heldSend.wait), and the caller is
// handed no inbox, which its sender ends.
//
// A request reads its watch's life before its held send starts (requestConfirmedOn's lifeCurrent),
// so through a request the loss reaches the held send's wait before its publish only in the moment
// between that read and the wait, which no seam holds apart, and the bound answers the same loss
// once it has run out. So the row drives sendConfirmedOn itself, under a marked ctx, with a watch
// whose life the drop has already ended: the request's context (connWatch.bound) has ended with
// the loss before the caller's wait starts its bound, so the wait reads the loss first. The sender
// is held before its publish (beforePublish) until the caller has answered, so the caller's own
// wait answers. Once the sender is let go and the connection is back, nothing reached the subject,
// though nats.go would have kept a publish made while it reconnected for the connection that came
// back, and the send's inbox is gone.
//
// The control is a held send whose wait leaves the gate open at the loss: it answers the loss with
// its send not known, and the row fails at the unsent flag.
func TestAHeldSendWhoseConnectionIsLostBeforeItsPublishAnswersTheLossUnsent(t *testing.T) {
	t.Parallel()
	client, hold := proxiedClient(t)
	conn := client.Connection()
	before := conn.NumSubscriptions()
	subject, responder, counted := answeringSubject(t, "lost-before-publish")
	ctx, cancel := context.WithTimeout(WithLockHeld(context.Background()), ownWait(t))
	defer cancel()
	watch := client.watchConnection()
	hold.Cut()
	t.Cleanup(hold.Restore)
	testwait.Receive(t, "the watched connection's life to end at the drop", watch.life)
	requestCtx, stopWatching := watch.bound(ctx)
	defer stopWatching()
	testwait.Receive(t, "the request's context to end at the loss", requestCtx.Done())
	if !lostWithConnection(requestCtx) {
		t.Fatalf("control: the request's context ended with %v, want the loss of its connection", context.Cause(requestCtx))
	}

	release := make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	var sender atomic.Uint64
	inbox, err := client.sendConfirmedOn(ctx, requestCtx, watch, &nats.Msg{Subject: subject, Data: []byte("{}")},
		func() (*nats.Subscription, error) {
			sender.Store(goroutinetest.ID())
			return conn.SubscribeSync(conn.NewInbox())
		},
		func() error {
			<-release
			return nil
		})
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || errors.Is(err, ErrWindowEndedBeforePublish) || ctx.Err() != nil {
		t.Fatalf("a held send whose connection was lost before its publish answered %v (unsent: %t, ctx: %v), want ErrRequestLostWithConnection, unsent, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	if inbox != nil {
		t.Fatal("the caller was handed the inbox of a send that published nothing, which its sender ends")
	}
	letGo()
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the held send's sender goroutine to end",
		func() bool { return sender.Load() != 0 && !goroutinetest.Live(sender.Load()) })
	hold.Restore()
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the connection to reconnect once the link was restored", conn.IsConnected)
	if reached := requestsReached(t, conn, responder, counted); reached != 0 {
		t.Fatalf("%d request(s) reached the subject of a send answered unsent at the loss", reached)
	}
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the sender to end the inbox of the send its caller left",
		func() bool { return conn.NumSubscriptions() == before })
}

// A request whose caller holds a lock across it, whose publish has passed the held send's gate and
// whose connection is then lost, answers the loss with its send not known, never unsent, while its
// ctx runs: the publish may still go out, since nats.go keeps a publish made while it reconnects
// for the connection that comes back, so nothing may tell the caller that nothing was sent
// (heldSend.wait, heldSendEnded). The row holds the sender as its publish passes the gate
// (publishGateOpens), before nats.go's publish, cuts the link, and reads the request's answer while
// the sender is still held, so the caller's own wait answers at the loss.
//
// The control is a held send whose caller answers a loss unsent whatever the gate says, where the
// row fails at the unsent flag.
func TestALockHeldRequestLostAfterItsPublishPassedTheGateAnswersTheLossSent(t *testing.T) {
	t.Parallel()
	client, hold := proxiedClient(t)
	conn := client.Connection()
	opened, release := make(chan struct{}), make(chan struct{})
	var openedOnce, releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	seam := func() {
		openedOnce.Do(func() { close(opened) })
		<-release
	}
	client.publishGateOpens.Store(&seam)
	t.Cleanup(func() { client.publishGateOpens.Store(nil) })

	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	answer := make(chan error, 1)
	go func() {
		_, err := client.requestConfirmed(WithLockHeld(ctx), fmt.Sprintf("held-send.lost-after-gate.%d", time.Now().UnixNano()), []byte("{}"))
		answer <- err
	}()
	select {
	case <-opened:
	case err := <-answer:
		t.Fatalf("control: the request answered %v before its publish passed the gate", err)
	case <-testwait.Context(t).Done():
		t.Fatal("control: gave up waiting for the request's publish to pass the gate")
	}
	hold.Cut()
	t.Cleanup(hold.Restore)
	err := testwait.Receive(t, "the request's answer at the loss, its sender still held", answer)
	if !errors.Is(err, ErrRequestLostWithConnection) || RequestUnsent(err) || errors.Is(err, ErrReconnecting) || ctx.Err() != nil {
		t.Fatalf("a request whose connection was lost after its publish passed the gate answered %v (unsent: %t, ctx: %v), want ErrRequestLostWithConnection with its send not known, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	letGo()
	hold.Restore()
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the connection to reconnect once the link was restored", conn.IsConnected)
}

// A held send whose subscribe or send panics answers its caller that panic as an error, and the
// process goes on (recoveredSend): the send runs on a goroutine of the bus's own, where a panic left
// to run would end the whole process, while a request with no lock held makes it on its caller's
// goroutine, where the caller's own recovery meets it. The answer names the panic's value, wraps it
// when it is an error, carries the stack that names where it panicked, is not unsent, and hands the
// caller the inbox when the subscribe had answered, which the caller then ends.
//
// The row drives heldSend itself, as the inbox rows do, and lets the sender answer before the
// caller waits, so the caller's wait reads that answer first and its bound before the publish plays
// no part.
//
// The control is the send run with no recovery: the panic ends the test binary.
func TestAHeldSendWhoseSendPanicsAnswersThePanic(t *testing.T) {
	t.Parallel()
	client, _ := proxiedClient(t, withLossAtOnce())
	conn := client.Connection()
	before := conn.NumSubscriptions()
	planted := errors.New("the row's planted panic")
	for _, place := range []struct {
		name      string
		subscribe func() (*nats.Subscription, error)
		send      func(publish func(*nats.Msg) error) error
		inbox     bool
		wraps     bool
	}{
		{
			name:      "subscribe",
			subscribe: func() (*nats.Subscription, error) { panic("the row's planted panic") },
			send: func(func(*nats.Msg) error) error {
				return errors.New("the send ran after its subscribe panicked")
			},
		},
		{
			name:      "send",
			subscribe: func() (*nats.Subscription, error) { return conn.SubscribeSync(conn.NewInbox()) },
			send:      func(func(*nats.Msg) error) error { panic(planted) },
			inbox:     true,
			wraps:     true,
		},
	} {
		t.Run(place.name, func(t *testing.T) {
			send := client.startHeldSend(conn, place.subscribe, place.send)
			testwait.WithinPolling(t, 30*time.Second, time.Millisecond, "the held send whose "+place.name+" panicked to answer",
				func() bool { return len(send.result) == 1 })
			result, answered, unsent := send.wait(context.Background())
			if !answered || unsent || result.err == nil {
				t.Fatalf("the caller's wait answered %t (unsent %t) with %v, want the send's answer", answered, unsent, result.err)
			}
			text := result.err.Error()
			if !strings.Contains(text, "panicked: the row's planted panic") || place.wraps != errors.Is(result.err, planted) ||
				!strings.Contains(text, "TestAHeldSendWhoseSendPanicsAnswersThePanic") || RequestUnsent(result.err) {
				t.Fatalf("a held send whose %s panicked answered %q, want the panic's value (wrapped when an error: %t) and the stack naming this row, not unsent", place.name, text, place.wraps)
			}
			if (result.inbox != nil) != place.inbox {
				t.Fatalf("the caller was handed inbox %v, want one: %t", result.inbox, place.inbox)
			}
			if result.inbox != nil {
				endReplies(result.inbox, true)
			}
		})
	}
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the caller's inbox to be gone once it ended it",
		func() bool { return conn.NumSubscriptions() == before })
}
