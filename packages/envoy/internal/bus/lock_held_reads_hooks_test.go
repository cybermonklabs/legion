//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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

func TestEachRequestFormThatFlushesEndsWhileNatsLockHoldsItsFlush(t *testing.T) {
	t.Parallel()
	for _, form := range stateForms() {
		if !form.flush {
			continue
		}
		for _, row := range []struct {
			event string
			lost  bool
			want  error
			not   []error
		}{
			{event: "the loss of its connection", lost: true, want: ErrRequestLostWithConnection, not: []error{nats.ErrConnectionClosed, ErrReconnecting}},
			{event: "its caller's cancel", want: context.Canceled, not: []error{ErrRequestLostWithConnection, ErrReconnecting}},
		} {
			if row.lost && form.rooms {
				continue
			}
			t.Run(form.name+" at "+row.event, func(t *testing.T) {
				t.Parallel()
				url := testnats.URL(t)
				replies := testnats.StartReplyHold(t, url)
				hold := testnats.StartHandshakeHold(t, replies.URL())
				client, err := Connect([]string{hold.URL()}, WithStreamSubjectsRefresh(time.Hour))
				if err != nil {
					t.Fatalf("connect through the holds: %v", err)
				}
				t.Cleanup(client.Close)
				conn := client.Connection()
				rig := &stateRig{client: client, hold: replies, at: stateHandle{conn: conn}}
				if form.rooms {
					rig.openRooms(t, url)
				}
				cell := &stateCell{rig: rig, form: form}
				life := lifeOf(conn)
				ctx, cancel := context.WithCancel(testnats.Context(t))
				defer cancel()

				replies.Hold(cell.subject())
				flush := replies.HoldFlush(cell.subject())
				call := startHeldCall(func() error {
					_, err := form.ask(ctx, client, rig.at)
					return err
				})
				testwait.Receive(t, "the hold to withhold the PONG of the request's flush", flush.Withheld())
				release := hold.HoldWriteLockUnfrozen(t, conn)
				if row.lost {
					life.reports <- nats.RECONNECTING
				} else {
					cancel()
				}
				err = answeredWhileHeld(t, conn, "the request through "+form.name+" at "+row.event+", nats.go's lock taken while its flush was open,", call)
				other := slices.ContainsFunc(row.not, func(not error) bool { return errors.Is(err, not) })
				if !errors.Is(err, row.want) || other || RequestUnsent(err) || (ctx.Err() == nil) != row.lost {
					t.Errorf("the request answered %v (unsent: %t, ctx: %v) at %s, nats.go's lock taken while its flush was open; want %v, sent, and none of %v", err, RequestUnsent(err), ctx.Err(), row.event, row.want, row.not)
				}
				release()
			})
		}
	}
}

func TestARequestCancelledWhileItWaitsForItsAnswerIsNotNamedAsUnsentWhileNatsLockIsHeld(t *testing.T) {
	t.Parallel()
	for _, form := range stateForms() {
		if !bool(form.flush) || form.rooms {
			continue
		}
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			replies := testnats.StartReplyHold(t, testnats.URL(t))
			hold := testnats.StartHandshakeHold(t, replies.URL())
			client, err := Connect([]string{hold.URL()}, WithStreamSubjectsRefresh(time.Hour))
			if err != nil {
				t.Fatalf("connect through the holds: %v", err)
			}
			t.Cleanup(client.Close)
			conn := client.Connection()
			ctx, cancel := context.WithCancel(testnats.Context(t))
			defer cancel()

			replies.Hold(stateSubject)
			call := startHeldCall(func() error {
				_, err := form.ask(ctx, client, stateHandle{conn: conn})
				return err
			})
			testwait.Until(t, "the request to wait for its answer", func() (string, bool) {
				frame := topFrame(call.id)
				return frame, strings.Contains(frame, "[select") && (strings.Contains(frame, ".nextMsgWithContext(") || strings.Contains(frame, ".requestCoreOn("))
			})
			release := hold.HoldWriteLockUnfrozen(t, conn)
			cancel()
			err = answeredWhileHeld(t, conn, "the request through "+form.name+" that waits for its answer as its caller cancels it", call)
			if !errors.Is(err, context.Canceled) || errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) || RequestUnsent(err) {
				t.Errorf("the request answered %v (unsent: %t), want its caller's cancel alone: the server has the request", err, RequestUnsent(err))
			}
			release()
		})
	}
}

func topFrame(id uint64) string {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range goroutinetest.Traces() {
		if strings.HasPrefix(trace, header) {
			state, frames, _ := strings.Cut(trace, "\n")
			frame, _, _ := strings.Cut(frames, "\n")
			return state + " " + frame
		}
	}
	return "no trace of the goroutine"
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
