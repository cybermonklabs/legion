//go:build testhooks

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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALockHeldRequestOnAnUnownedConnectionAnswersTheLossWhenItsWatchWaitsForNatsLock(t *testing.T) {
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	unowned := testnats.Connect(t, hold.URL())
	subject, responder, counted := answeringSubject(t, "unowned-watch")
	t.Cleanup(func() { heldStateReadBegins.Store(nil) })

	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	call, proceed := stopBeforeRead(t, func(seam func()) {
		begins := func(conn *nats.Conn) {
			if conn == unowned {
				seam()
			}
		}
		heldStateReadBegins.Store(&begins)
	}, func() error {
		_, err := RequestConfirmedMsgOnConn(WithLockHeld(ctx), unowned, &nats.Msg{Subject: subject, Data: []byte("{}")})
		return err
	})
	release := hold.HoldWriteLockUnfrozen(t, unowned)
	proceed()
	err := answeredWhileHeld(t, unowned, "a request on a connection no client owns whose watch waits for nats.go's lock", call)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || ctx.Err() != nil {
		t.Errorf("the request on a connection no client owns answered %v (unsent: %t, ctx: %v) while nats.go's lock held its watch, want ErrRequestLostWithConnection, unsent, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	release()
	if reached := requestsReached(t, unowned, responder, counted); reached != 0 {
		t.Errorf("the request answered unsent and %d request(s) reached the responder's subject", reached)
	}
}

func TestALockHeldConsumerUpdateAnswersTheLossWhenItsVersionReadWaitsForNatsLock(t *testing.T) {
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	t.Cleanup(func() { heldStateReadBegins.Store(nil) })

	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	release, call := heldReconnectRead(t, hold, conn, func(seam func()) {
		begins := func(read *nats.Conn) {
			if read == conn {
				seam()
			}
		}
		heldStateReadBegins.Store(&begins)
	}, func() error {
		_, err := client.UpdateExistingConsumer(WithLockHeld(ctx), Stream, nats.ConsumerConfig{Durable: "lock-held-version-read"})
		return err
	})
	err := answeredWhileHeld(t, conn, "a consumer update whose version read waits for nats.go's lock", call)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || ctx.Err() != nil {
		t.Errorf("the consumer update answered %v (unsent: %t, ctx: %v) while nats.go's lock held its read of the server's version, want ErrRequestLostWithConnection, unsent, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	release()
}

func TestAConsumerUpdateEndsWithItsContextWhileNatsLockHoldsItsVersionRead(t *testing.T) {
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	t.Cleanup(func() { heldStateReadBegins.Store(nil) })

	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	call, proceed := stopBeforeRead(t, func(seam func()) {
		begins := func(read *nats.Conn) {
			if read == conn {
				seam()
			}
		}
		heldStateReadBegins.Store(&begins)
	}, func() error {
		_, err := client.UpdateExistingConsumer(ctx, Stream, nats.ConsumerConfig{Durable: "bounded-version-read"})
		return err
	})
	release := hold.HoldWriteLockUnfrozen(t, conn)
	proceed()
	cancel()
	err := answeredWhileHeld(t, conn, "a consumer update whose version read waits for nats.go's lock as its caller cancels it", call)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("the consumer update answered %v while nats.go's lock held its read of the server's version, want its caller's cancel", err)
	}
	release()
}

func TestARequestThatEndsWhileNatsLockHoldsItsSubscribeSendsNothingAndLeavesNoInbox(t *testing.T) {
	t.Parallel()
	forms := stateForms()
	for _, form := range stateForms() {
		if call := form.call; call != nil {
			form.name += ".lock-held"
			form.call = func(ctx context.Context, client *Client, subject string) (*nats.Msg, error) {
				return call(WithLockHeld(ctx), client, subject)
			}
			forms = append(forms, form)
		}
	}
	for _, form := range forms {
		if form.call == nil {
			continue
		}
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			var beforeSend atomic.Pointer[func()]
			client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour), withBeforeRequestSend(func() {
				if seam := beforeSend.Swap(nil); seam != nil {
					(*seam)()
				}
			}))
			conn := client.Connection()
			subject, responder, counted := answeringSubject(t, "subscribe."+form.name)
			inboxes := conn.NumSubscriptions()
			ctx, cancel := context.WithCancel(testnats.Context(t))
			defer cancel()
			call, proceed := stopBeforeRead(t, func(seam func()) { beforeSend.Store(&seam) }, func() error {
				_, err := form.call(ctx, client, subject)
				return err
			})
			release := hold.HoldWriteLockUnfrozen(t, conn)
			proceed()
			cancel()
			err := answeredWhileHeld(t, conn, "the request whose subscribe waits for nats.go's lock as its caller cancels it", call)
			if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrWindowEndedBeforePublish) && !errors.Is(err, ErrReconnecting) {
				t.Errorf("the request answered %v, want its caller's cancel, and that it ended before its publish", err)
			}
			release()
			if reached := requestsReached(t, conn, responder, counted); reached != 0 {
				t.Errorf("%d request(s) reached the responder's subject, want none: the request ended before its publish", reached)
			}
			untilSubscriptions(t, conn, inboxes, "the inbox of the request that had ended to be gone once nats.go's lock was free")
		})
	}
}

func TestALockHeldRequestWithoutAdmissionAnswersTheLossWhenItsReadsWaitForNatsLock(t *testing.T) {
	t.Parallel()
	var beforeSend atomic.Pointer[func()]
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour), withBeforeRequestSend(func() {
		if hook := beforeSend.Swap(nil); hook != nil {
			(*hook)()
		}
	}))
	conn := client.Connection()
	var calls atomic.Int64
	requestOn := func(on *Client) func(ctx context.Context) (*nats.StreamInfo, error) {
		return func(ctx context.Context) (*nats.StreamInfo, error) {
			calls.Add(1)
			return on.JS().StreamInfo(Stream, nats.Context(ctx))
		}
	}
	request := requestOn(client)

	t.Run("watch_read", func(t *testing.T) {
		lossClient, lossHold := heldHandshakeClient(t, withLossAtOnce(), WithStreamSubjectsRefresh(time.Hour))
		for _, form := range []struct {
			name   string
			client *Client
			hold   *testnats.HandshakeHold
			mark   func(context.Context) context.Context
		}{
			{name: "marked", client: client, hold: hold, mark: WithLockHeld},
			{name: "loss_at_once_client", client: lossClient, hold: lossHold, mark: func(ctx context.Context) context.Context { return ctx }},
		} {
			t.Run(form.name, func(t *testing.T) {
				calls.Store(0)
				held := form.client.Connection()
				form.hold.HoldReconnectUntilEnded(t, held)
				ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
				defer cancel()
				call := startHeldCall(func() error {
					_, err := RequestOnConnectionWithoutWait(form.mark(ctx), form.client, requestOn(form.client))
					return err
				})
				err := answeredWhileHeld(t, held, "a request without admission whose watch waits for nats.go's lock", call)
				if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || calls.Load() != 0 || ctx.Err() != nil {
					t.Errorf("the request answered %v (unsent: %t, ctx: %v) after %d request(s), want ErrRequestLostWithConnection, unsent, while ctx runs, and none", err, RequestUnsent(err), ctx.Err(), calls.Load())
				}
				releaseUntilConnected(t, form.hold, held)
			})
		}
	})
	t.Run("status_read", func(t *testing.T) {
		calls.Store(0)
		ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
		defer cancel()
		release, call := heldReconnectRead(t, hold, conn, func(seam func()) { beforeSend.Store(&seam) }, func() error {
			_, err := RequestOnConnectionWithoutWait(WithLockHeld(ctx), client, request)
			return err
		})
		err := answeredWhileHeld(t, conn, "a request without admission whose status read waits for nats.go's lock", call)
		if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || calls.Load() != 0 || ctx.Err() != nil {
			t.Errorf("the request answered %v (unsent: %t, ctx: %v) after %d request(s), want ErrRequestLostWithConnection, unsent, while ctx runs, and none", err, RequestUnsent(err), ctx.Err(), calls.Load())
		}
		release()
	})
	t.Run("caller_deadline_on_live_connection", func(t *testing.T) {
		calls.Store(0)
		release := hold.HoldWriteLockUnfrozen(t, conn)
		defer release()
		ctx, cancel := context.WithTimeout(context.Background(), 3*ConnLockWait)
		defer cancel()
		call := startHeldCall(func() error {
			_, err := RequestOnConnectionWithoutWait(WithLockHeld(ctx), client, request)
			return err
		})
		err := answeredWhileHeld(t, conn, "a marked request on a live connection at its deadline", call)
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) || calls.Load() != 0 {
			t.Fatalf("live connection: got %v after %d sends, want only the caller's deadline and no send", err, calls.Load())
		}
	})
	t.Run("no_lock_held_control", func(t *testing.T) {
		calls.Store(0)
		release := hold.HoldWriteLockUnfrozen(t, conn)
		ctx, cancel := context.WithTimeout(context.Background(), heldBound)
		defer cancel()
		err := testnats.Answers(t, "a request without admission made with no lock held", func() error {
			_, err := RequestOnConnectionWithoutWait(ctx, client, request)
			return err
		})[0]
		if !errors.Is(err, ErrReconnecting) || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrRequestLostWithConnection) {
			t.Errorf("control: the request made with no lock held answered %v, want its ctx's end while it waited for the lock", err)
		}
		release()
	})
	t.Run("connection_down", func(t *testing.T) {
		calls.Store(0)
		reconnecting := conn.StatusChanged(nats.RECONNECTING)
		hold.Cut()
		t.Cleanup(hold.Restore)
		if conn.Status() != nats.RECONNECTING {
			testwait.Receive(t, "the connection to report RECONNECTING", reconnecting)
		}
		conn.RemoveStatusListener(reconnecting)
		ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
		defer cancel()
		err := testnats.Answers(t, "a request without admission made under a held lock while its connection is down", func() error {
			_, err := RequestOnConnectionWithoutWait(WithLockHeld(ctx), client, request)
			return err
		})[0]
		if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || calls.Load() != 0 {
			t.Errorf("the request made while its connection was down answered %v (unsent: %t) after %d request(s), want ErrRequestLostWithConnection, unsent, and none", err, RequestUnsent(err), calls.Load())
		}
		hold.Restore()
		testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the connection to reconnect once the proxy was restored", conn.IsConnected)
	})
}

func TestALockHeldRequestNamesItsErrorWithinConnLockWaitWhileNatsLockIsHeld(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name    string
		options []ConnectOption
		mark    func(context.Context) context.Context
	}{
		{name: "marked", mark: WithLockHeld},
		{name: "loss_at_once_client", options: []ConnectOption{withLossAtOnce()}, mark: func(ctx context.Context) context.Context { return ctx }},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			client, hold := heldHandshakeClient(t, append([]ConnectOption{WithStreamSubjectsRefresh(time.Hour)}, form.options...)...)
			conn := client.Connection()
			t.Cleanup(func() { client.replyWaitBegins.Store(nil) })
			ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
			defer cancel()
			release, call := heldReconnectRead(t, hold, conn, func(seam func()) { client.replyWaitBegins.Store(&seam) }, func() error {
				_, err := client.requestConfirmed(form.mark(ctx), fmt.Sprintf("lock-held.no-responders.%d", time.Now().UnixNano()), []byte("{}"))
				return err
			})
			err := answeredWhileHeld(t, conn, "a request whose error is named while nats.go's lock is held", call)
			if !errors.Is(err, nats.ErrNoResponders) || !errors.Is(err, ErrReconnecting) || ctx.Err() != nil {
				t.Errorf("the request answered %v (ctx: %v) while nats.go's lock held the read that names its error, want nats.ErrNoResponders named as made while nats.go reconnects, while ctx runs", err, ctx.Err())
			}
			release()
		})
	}
}

func TestALockHeldRequestWhoseConnectionDroppedBeforeItsSendAnswersTheLoss(t *testing.T) {
	t.Parallel()
	var armed atomic.Pointer[func()]
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour), withBeforeRequestSend(func() {
		if seam := armed.Swap(nil); seam != nil {
			(*seam)()
		}
	}))
	conn := client.Connection()
	stored := contracts.LegacyAgentSubject(fmt.Sprintf("ses_lock_held_dropped_%d", time.Now().UnixNano()))
	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	call, proceed := stopBeforeRead(t, func(seam func()) { armed.Store(&seam) }, func() error {
		_, err := client.LastStoredMessage(WithLockHeld(ctx), stored)
		return err
	})
	life := lifeOf(conn).current()
	hold.HoldReconnectUntilEnded(t, conn)
	testwait.Receive(t, "the connection's life to end at the drop", life)
	proceed()
	err := answeredWhileHeld(t, conn, "the read whose connection dropped before its send, while a handshake holds nats.go's lock,", call)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || ctx.Err() != nil {
		t.Errorf("the read whose connection dropped before its send answered %v (unsent: %t, ctx: %v), want ErrRequestLostWithConnection, unsent, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	releaseUntilConnected(t, hold, conn)
}

func TestALockHeldRequestGivesItsReadBeforeThePublishConnLockWait(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	subject, responder, counted := answeringSubject(t, "before-publish")
	t.Cleanup(func() { client.beforeConfirmedPublish.Store(nil) })
	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	release, call := heldReconnectRead(t, hold, conn, func(seam func()) {
		begins := func(context.Context) { seam() }
		client.beforeConfirmedPublish.Store(&begins)
	}, func() error {
		_, err := client.requestConfirmed(WithLockHeld(ctx), subject, []byte("{}"))
		return err
	})
	err := answeredWhileHeld(t, conn, "a request whose read before its publish waits for nats.go's lock", call)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || ctx.Err() != nil {
		t.Errorf("the request answered %v (unsent: %t, ctx: %v) while nats.go's lock held its read before the publish, want ErrRequestLostWithConnection, unsent, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	release()
	if reached := requestsReached(t, conn, responder, counted); reached != 0 {
		t.Errorf("the request answered unsent and %d request(s) reached the responder's subject", reached)
	}
}

func TestALockHeldGatedRequestGivesItsMarkerReadConnLockWait(t *testing.T) {
	t.Parallel()
	var beforeSend atomic.Pointer[func()]
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour), withBeforeRequestSend(func() {
		if hook := beforeSend.Swap(nil); hook != nil {
			(*hook)()
		}
	}))
	conn := client.Connection()
	subject, responder, counted := answeringSubject(t, "gated")
	gate := &markerGate{}
	gate.openFor(conn, conn.Stats().Reconnects)
	client.marker.Store(gate)
	if err := client.MarkerUnread(); err != nil {
		t.Fatalf("control: the marker gate is shut (%v), so the gated request would read nothing of nats.go's for it", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	release, call := heldReconnectRead(t, hold, conn, func(seam func()) { beforeSend.Store(&seam) }, func() error {
		_, err := client.requestGated(WithLockHeld(ctx), &nats.Msg{Subject: subject, Data: []byte("{}")})
		return err
	})
	err := answeredWhileHeld(t, conn, "a gated request whose marker read waits for nats.go's lock", call)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || errors.Is(err, ErrMarkerUnread) || ctx.Err() != nil {
		t.Errorf("the gated request answered %v (unsent: %t, ctx: %v) while nats.go's lock held its marker read, want ErrRequestLostWithConnection, unsent, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	release()
	if reached := requestsReached(t, conn, responder, counted); reached != 0 {
		t.Errorf("the gated request answered unsent and %d request(s) reached the responder's subject", reached)
	}
}

func TestACreateWhosePublishMayStillGoOutStaysOpen(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		large bool
		at    []string
	}{
		{name: "left behind in its write", large: true, at: []string{".PublishMsg(", "poll.(*FD).Write("}},
		{name: "made, and its flush ended early", at: []string{".FlushWithContext("}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, hold := heldHandshakeClient(t)
			conn := client.Connection()
			subject, _, counted := answeringSubject(t, "left-create")
			type ownRequest struct{}
			freezes := func(requestCtx context.Context) {
				if requestCtx.Value(ownRequest{}) != nil {
					hold.Freeze()
				}
			}
			client.beforeConfirmedPublish.Store(&freezes)
			ctx, cancel := context.WithCancel(context.WithValue(testnats.Context(t), ownRequest{}, true))
			defer cancel()
			request := &nats.Msg{Subject: subject}
			if row.large {
				stalled := hold.FreezeWrite(t, conn)
				stalled.Thaw()
				if err, _ := stalled.Ended(t); err != nil {
					t.Fatalf("the publishes that shrank the send buffer ended with %v", err)
				}
				request.Data = make([]byte, conn.MaxPayload())
			}
			create := &SentCreate{}
			create.Sends()
			call := startHeldCall(func() error {
				_, err := client.request(ctx, request, false, 0)
				create.Answers(nil, err)
				return err
			})
			awaitLeftIn(t, call, row.at...)
			cancel()
			err := testwait.Receive(t, "the create to answer once its caller cancels it", call.answer)
			if !errors.Is(err, context.Canceled) || neverServed(err) || !create.Open() {
				t.Errorf("the create answered %v, never served: %t, open: %t, want its caller's cancel, false and true: its publish can still go out", err, neverServed(err), create.Open())
			}
			hold.Restore()
			if _, err := counted.NextMsgWithContext(testnats.Context(t)); err != nil {
				t.Errorf("the publish did not go out once the connection took it: %v", err)
			}
		})
	}
}

func TestAWindowRequestHandsOutItsAcknowledgementWhileAWriteHoldsItsConnection(t *testing.T) {
	t.Parallel()
	w, _ := pinnedThroughProxy(t)
	item := internalBatchOf("T-R12-request-held", "request-held", 1)[0]
	waiting, goOn := make(chan (<-chan *nats.Msg), 1), make(chan struct{})
	proceed := sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(proceed)
	begins := func(replies <-chan *nats.Msg) {
		waiting <- replies
		<-goOn
	}
	w.requestWaitBegins.Store(&begins)
	t.Cleanup(func() { w.requestWaitBegins.Store(nil) })
	answer, err := w.request(item.Topic, item, RequestOptions{MsgID: StoredMsgID(item), Timeout: time.Minute})
	if err != nil {
		t.Fatalf("control: the window request was refused before it was sent: %v", err)
	}
	call := startHeldCall(func() error {
		_, err := answer()
		return err
	})
	replies := testwait.Receive(t, "the window request's wait for its answer to begin", waiting)
	testwait.Eventually(t, "the stream's acknowledgement to reach the window request's inbox", func() bool { return len(replies) > 0 })
	release := testnats.StartHandshakeHold(t, testnats.URL(t)).HoldWriteLockUnfrozen(t, w.conn)
	proceed()
	err = answeredWhileHeld(t, w.conn, "a window request whose acknowledgement was queued before a write held its connection", call)
	release()
	if err != nil {
		t.Fatalf("a window request whose acknowledgement was queued before a write held its connection answered %v, want the acknowledgement before the write let the connection go", err)
	}
}

func TestAWindowRequestsExpiryDoesNotWaitForTheStateReadAfterItsFlush(t *testing.T) {
	t.Parallel()
	expiries := make(chan requestExpiry, 1)
	w, proxy := pinnedThroughProxy(t, WithRequestExpiry(func(time.Time) (<-chan struct{}, func()) {
		armed := requestExpiry{expire: make(chan struct{}), settled: make(chan struct{})}
		expiries <- armed
		return armed.expire, sync.OnceFunc(func() { close(armed.settled) })
	}))
	held := proxy.WithholdPublishAck(Stream, 1)
	defer held.Release()
	item := internalBatchOf("T-R13-state-read", "state-read", 1)[0]
	flushes, goOn := make(chan uint64, 1), make(chan struct{})
	proceed := sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(proceed)
	flushAnswered := func(subject string) {
		if subject != item.Topic {
			return
		}
		flushes <- goroutinetest.ID()
		<-goOn
	}
	w.client.confirmFlushAnswered.Store(&flushAnswered)
	t.Cleanup(func() { w.client.confirmFlushAnswered.Store(nil) })
	answer, err := w.request(item.Topic, item, RequestOptions{MsgID: StoredMsgID(item), Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("control: the window request was refused before it was sent: %v", err)
	}
	call := startHeldCall(func() error {
		_, err := answer()
		return err
	})
	expiry := testwait.Receive(t, "the window request's expiry to be armed", expiries)
	flush := testwait.Receive(t, "the window request's flush to be answered", flushes)
	testwait.Receive(t, "the stream's acknowledgement of the window request to be held", held.Held())
	release := testnats.StartHandshakeHold(t, testnats.URL(t)).HoldWriteLockUnfrozen(t, w.conn)
	proceed()
	close(expiry.expire)
	var (
		got    error
		parked bool
	)
	testwait.Until(t, "the window request to answer at its expiry while a write holds the read of its connection's state after its flush", func() (string, bool) {
		select {
		case got = <-call.answer:
			return "answered", true
		default:
		}
		if parkedOnConnLock(flush) {
			parked = true
			return "its flush parked taking nats.go's connection lock", true
		}
		return "no answer yet", false
	})
	if parked {
		t.Fatal("the window request's read of its connection's state after its flush waits for nats.go's connection lock with no bound, so its expiry waits for that read")
	}
	testnats.RequireLockHeld(t, w.conn)
	release()
	if !errors.Is(got, ErrNotAcknowledged) || !errors.Is(got, ErrPublishUnconfirmed) || errors.Is(got, ErrUnavailable) {
		t.Fatalf("a window request whose read of its connection's state after its flush was held answered %v at its expiry, want ErrNotAcknowledged with ErrPublishUnconfirmed, not ErrUnavailable", got)
	}
}

func answeredThenMarked(t *testing.T, conn *nats.Conn, what string) (subject string, marked *nats.Subscription) {
	t.Helper()
	responder := testnats.Connect(t, testnats.URL(t))
	subject = fmt.Sprintf("queued.%s.%d", what, time.Now().UnixNano())
	mark := subject + ".mark"
	marked, err := conn.SubscribeSync(mark)
	if err != nil {
		t.Fatalf("subscribe to the mark that follows the answer: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the subscription to the mark: %v", err)
	}
	if _, err := responder.Subscribe(subject, func(msg *nats.Msg) {
		_ = msg.Respond([]byte("answer"))
		_ = responder.Publish(mark, nil)
	}); err != nil {
		t.Fatalf("subscribe the responder: %v", err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatalf("flush the responder: %v", err)
	}
	return subject, marked
}

func untilMarked(t *testing.T, marked *nats.Subscription, what string) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		queued, _, err := marked.Pending()
		return err == nil && queued > 0
	})
}

type queuedAnswerEnd struct {
	name string
	held bool
}

var queuedAnswerEnds = []queuedAnswerEnd{
	{name: "its caller ends"},
	{name: "a write holds its connection", held: true},
}

func answeredAfterItsEnd(t *testing.T, end queuedAnswerEnd, hold *testnats.HandshakeHold, conn *nats.Conn, what string, cancel, proceed func(), call heldCall) error {
	t.Helper()
	if !end.held {
		cancel()
		proceed()
		return testwait.Receive(t, what+" to answer once its caller ended", call.answer)
	}
	release := hold.HoldWriteLockUnfrozen(t, conn)
	proceed()
	err := answeredWhileHeld(t, conn, what+" whose answer was queued before a write held its connection", call)
	release()
	return err
}

func TestAConfirmedRequestKeepsTheAnswerQueuedBeforeItsEnd(t *testing.T) {
	t.Parallel()
	for _, end := range queuedAnswerEnds {
		t.Run("the answer is queued and then "+end.name, func(t *testing.T) {
			t.Parallel()
			client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
			conn := client.Connection()
			subject, marked := answeredThenMarked(t, conn, "confirmed")
			reached, goOn := make(chan struct{}), make(chan struct{})
			proceed := sync.OnceFunc(func() { close(goOn) })
			t.Cleanup(proceed)
			waits := sync.OnceFunc(func() {
				close(reached)
				<-goOn
			})
			client.replyWaitBegins.Store(&waits)
			t.Cleanup(func() { client.replyWaitBegins.Store(nil) })
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			var answer *nats.Msg
			call := startHeldCall(func() error {
				var err error
				answer, err = client.requestConfirmed(ctx, subject, []byte("{}"))
				return err
			})
			testwait.Receive(t, "the confirmed request to reach its wait for the answer", reached)
			untilMarked(t, marked, "the answer to be queued in the confirmed request's inbox")
			err := answeredAfterItsEnd(t, end, hold, conn, "the confirmed request", cancel, proceed, call)
			if err != nil || answer == nil || string(answer.Data) != "answer" {
				t.Fatalf("a confirmed request whose answer was queued in its inbox before %s answered %v, %v, want the queued answer", end.name, answer, err)
			}
		})
	}
}

var ownReplyReadsHeld sync.Map

var holdingOwnReplyReads = sync.OnceFunc(func() {
	read := func(subject string) {
		if hold, ok := ownReplyReadsHeld.Load(subject); ok {
			hold.(func())()
		}
	}
	ownReplyRead.Store(&read)
})

func TestARequestOnItsOwnReplyKeepsTheAnswerQueuedBeforeItsEnd(t *testing.T) {
	t.Parallel()
	for _, end := range queuedAnswerEnds {
		t.Run("the answer is queued and then "+end.name, func(t *testing.T) {
			t.Parallel()
			hold := testnats.StartHandshakeHold(t, testnats.URL(t))
			conn := testnats.Connect(t, hold.URL())
			subject, marked := answeredThenMarked(t, conn, "own-reply")
			holdingOwnReplyReads()
			reached, goOn := make(chan struct{}), make(chan struct{})
			proceed := sync.OnceFunc(func() { close(goOn) })
			t.Cleanup(proceed)
			ownReplyReadsHeld.Store(subject, sync.OnceFunc(func() {
				close(reached)
				<-goOn
			}))
			t.Cleanup(func() { ownReplyReadsHeld.Delete(subject) })
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			var answer *nats.Msg
			call := startHeldCall(func() error {
				var err error
				answer, err = askOnce(ctx, conn, repliesOnOwnInbox(conn), &nats.Msg{Subject: subject})
				return err
			})
			testwait.Receive(t, "the request on its own reply to reach its read", reached)
			untilMarked(t, marked, "the answer to be queued on the request's own reply")
			err := answeredAfterItsEnd(t, end, hold, conn, "the request on its own reply", cancel, proceed, call)
			if err != nil || answer == nil || string(answer.Data) != "answer" {
				t.Fatalf("a request on its own reply whose answer was queued before %s answered %v, %v, want the queued answer", end.name, answer, err)
			}
		})
	}
}

const heldAnswerGuard = 10 * time.Second

func answeredBeforeRelease(t *testing.T, conn *nats.Conn, what string, answer <-chan error) error {
	t.Helper()
	err, answered := testwait.Within(answer, heldAnswerGuard)
	if !answered {
		t.Fatalf("%s gave no answer within %s while a write held its connection, want the answer before the write let the connection go", what, heldAnswerGuard)
	}
	testnats.RequireLockHeld(t, conn)
	return err
}

func TestATransferReadKeepsTheAnswerQueuedBeforeItsEnd(t *testing.T) {
	t.Parallel()
	for _, end := range queuedAnswerEnds {
		t.Run("the answer is queued and then "+end.name, func(t *testing.T) {
			t.Parallel()
			client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
			conn := client.Connection()
			subject, marked := answeredThenMarked(t, conn, "transfer-read")
			holdingOwnReplyReads()
			reached, goOn := make(chan struct{}), make(chan struct{})
			proceed := sync.OnceFunc(func() { close(goOn) })
			t.Cleanup(proceed)
			ownReplyReadsHeld.Store(subject, sync.OnceFunc(func() {
				close(reached)
				<-goOn
			}))
			t.Cleanup(func() { ownReplyReadsHeld.Delete(subject) })
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			reads := ownReplyRequests{client: client, replies: repliesUnder(TransferReplyPrefix)}
			var answer *nats.Msg
			call := startHeldCall(func() error {
				var err error
				answer, err = reads.RequestWithContext(ctx, subject, nil)
				return err
			})
			testwait.Receive(t, "the transfer read to reach the read of its reply", reached)
			untilMarked(t, marked, "the answer to be queued on the transfer read's reply")
			var err error
			if end.held {
				release := hold.HoldWriteLockUnfrozen(t, conn)
				proceed()
				err = answeredBeforeRelease(t, conn, "a transfer read whose answer was queued before a write held its connection", call.answer)
				release()
			} else {
				cancel()
				testwait.Quiet(t, "the answer of a transfer read whose caller ended while its reply was queued", call.answer, time.Second,
					"the read waits for its worker, which the test holds at the read of the reply; no state shows that wait, and a read that gave up on its caller's end answers at once")
				proceed()
				err = testwait.Receive(t, "the transfer read to answer once its worker read the reply", call.answer)
			}
			if err != nil || answer == nil || string(answer.Data) != "answer" || !strings.HasPrefix(answer.Subject, TransferReplyPrefix) {
				t.Fatalf("a transfer read whose answer was queued on its reply before %s answered %v, %v, want the queued answer on an address under %s", end.name, answer, err, TransferReplyPrefix)
			}
		})
	}
}
