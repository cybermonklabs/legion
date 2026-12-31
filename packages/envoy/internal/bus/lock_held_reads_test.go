//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const heldCallWindow = 15 * time.Second

func answeringSubject(t *testing.T, what string) (subject string, responder *nats.Conn, counted *nats.Subscription) {
	t.Helper()
	responder = testnats.Connect(t, testnats.URL(t))
	subject = fmt.Sprintf("lock-held.%s.%d", what, time.Now().UnixNano())
	if _, err := responder.Subscribe(subject, func(msg *nats.Msg) { _ = msg.Respond([]byte("answer")) }); err != nil {
		t.Fatalf("subscribe the responder: %v", err)
	}
	counted, err := responder.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe the counter: %v", err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatalf("flush the responder: %v", err)
	}
	return subject, responder, counted
}

func requestsReached(t *testing.T, conn, responder *nats.Conn, counted *nats.Subscription) int {
	t.Helper()
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the client's connection: %v", err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatalf("flush the responder: %v", err)
	}
	reached, _, err := counted.Pending()
	if err != nil {
		t.Fatalf("count the requests that reached the subject: %v", err)
	}
	return reached
}

type heldCall struct {
	answer <-chan error
	id     uint64
}

func startHeldCall(call func() error) heldCall {
	answer, started := make(chan error, 1), make(chan uint64, 1)
	go func() {
		started <- goroutinetest.ID()
		answer <- call()
	}()
	return heldCall{answer: answer, id: <-started}
}

func stopBeforeRead(t *testing.T, set func(func()), call func() error) (heldCall, func()) {
	t.Helper()
	reached, resume := make(chan struct{}), make(chan struct{})
	proceed := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(proceed)
	set(sync.OnceFunc(func() {
		close(reached)
		<-resume
	}))
	started := startHeldCall(call)
	select {
	case <-reached:
		return started, proceed
	case err := <-started.answer:
		t.Fatalf("the request answered %v before reaching the read", err)
	case <-testwait.Context(t).Done():
		t.Fatal("the request never reached the read")
	}
	return heldCall{}, nil
}

func heldReconnectRead(t *testing.T, hold *testnats.HandshakeHold, conn *nats.Conn, set func(func()), call func() error) (func(), heldCall) {
	t.Helper()
	started, proceed := stopBeforeRead(t, set, call)
	release := hold.HoldWriteLockUnfrozen(t, conn)
	life := followed(conn)
	if life == nil || !life.reportsUp() {
		t.Fatal("the client has no live status before the reconnect report")
	}
	life.states <- nats.RECONNECTING
	if life.reportsUp() {
		t.Fatal("the status record missed the reconnect report")
	}
	proceed()
	return func() {
		life.states <- nats.CONNECTED
		release()
	}, started
}

func answeredWhileHeld(t *testing.T, conn *nats.Conn, what string, call heldCall) error {
	t.Helper()
	var (
		err    error
		parked bool
	)
	testwait.Until(t, what+" to answer while nats.go's connection lock is held", func() (string, bool) {
		select {
		case err = <-call.answer:
			return "answered", true
		default:
		}
		if parkedOnConnLock(call.id) {
			parked = true
			return "parked taking nats.go's connection lock", true
		}
		return "no answer yet", false
	})
	if parked {
		t.Fatalf("%s waits for nats.go's connection lock on its caller's goroutine, with no bound but nats.go's", what)
	}
	testnats.RequireLockHeld(t, conn)
	return err
}

func parkedOnConnLock(id uint64) bool {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range goroutinetest.Traces() {
		if !strings.HasPrefix(trace, header) {
			continue
		}
		state, _, _ := strings.Cut(trace, "\n")
		return strings.Contains(state, "[sync.") && strings.Contains(trace, "sync.(*RWMutex).") && strings.Contains(trace, natsFrame)
	}
	return false
}

const natsFrame = "github.com/nats-io/nats%2ego."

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

func TestAPublishLeftWaitingForNatsLockAnswersThatItMayHaveGoneOut(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	subject, _, counted := answeringSubject(t, "left-publish")
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	release := hold.HoldWriteLockUnfrozen(t, conn)
	call := startHeldCall(func() error { return publishUnder(ctx, conn, &nats.Msg{Subject: subject, Data: []byte("{}")}) })
	cancel()
	err := answeredWhileHeld(t, conn, "a publish that waits for nats.go's lock as its caller cancels it", call)
	var sent flushFailed
	if !errors.As(err, &sent) || !errors.Is(err, context.Canceled) || errors.Is(err, ErrWindowEndedBeforePublish) {
		t.Errorf("the publish answered %v, want its caller's cancel as a failed flush, which says that the message may have gone out", err)
	}
	release()
	if _, err := counted.NextMsgWithContext(testnats.Context(t)); err != nil {
		t.Errorf("the publish left behind did not go out once nats.go's lock was free: %v", err)
	}
}

type lockBeforePublish struct {
	context.Context
	stateRead atomic.Bool
	lock      func()
}

func (c *lockBeforePublish) Done() <-chan struct{} {
	c.stateRead.Store(true)
	return c.Context.Done()
}

func (c *lockBeforePublish) Err() error {
	err := c.Context.Err()
	if c.stateRead.Load() {
		c.lock()
	}
	return err
}

func TestARequestsPublishEndsWithItsRequestWhileNatsLockIsHeld(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	subject, _, counted := answeringSubject(t, "bounded-publish")
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	type taken struct {
		release func()
		err     error
	}
	locked := make(chan taken, 1)
	request := &lockBeforePublish{Context: ctx, lock: sync.OnceFunc(func() {
		release, err := hold.TakeWriteLock(conn)
		locked <- taken{release, err}
	})}
	wentOut := false
	call := startHeldCall(func() (err error) {
		wentOut, err = client.publishConfirmedNoting(ctx, request, client.watchConnection(), &nats.Msg{Subject: subject, Data: []byte("{}")})
		return err
	})
	lock := testwait.Receive(t, "nats.go's lock to be taken between the publish's read of the connection and its send", locked)
	if lock.err != nil {
		t.Fatalf("take nats.go's lock: %v", lock.err)
	}
	t.Cleanup(lock.release)
	cancel()
	err := answeredWhileHeld(t, conn, "a request whose publish waits for nats.go's lock as its caller cancels it", call)
	if !errors.Is(err, context.Canceled) || !mayHaveGoneOut(err) || !wentOut {
		t.Errorf("the request answered %v, went out: %t, want its caller's cancel, and that its publish may have gone out", err, wentOut)
	}
	lock.release()
	if _, err := counted.NextMsgWithContext(testnats.Context(t)); err != nil {
		t.Errorf("the publish left behind did not go out once nats.go's lock was free: %v", err)
	}
}

func awaitLeftIn(t *testing.T, call heldCall, frames ...string) {
	t.Helper()
	started := fmt.Sprintf("in goroutine %d\n", call.id)
	testwait.Until(t, "the create to wait on a goroutine of its own in "+strings.Join(frames, " and "), func() (int, bool) {
		waiting := 0
		for _, trace := range goroutinetest.Traces() {
			if strings.Contains(trace, started) && !slices.ContainsFunc(frames, func(frame string) bool { return !strings.Contains(trace, frame) }) {
				waiting++
			}
		}
		return waiting, waiting == 1
	})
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

func TestACreateWhoseSubscribeIsLeftAtNatsLockWasNotSent(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	subject, responder, counted := answeringSubject(t, "unsent-create")
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	watch := client.watchConnection()
	create := &SentCreate{}
	create.Sends()
	release := hold.HoldWriteLockUnfrozen(t, conn)
	call := startHeldCall(func() error {
		_, err := client.requestConfirmedOn(ctx, watch, &nats.Msg{Subject: subject}, false, 0)
		create.Answers(nil, err)
		return err
	})
	awaitLeftIn(t, call, ".SubscribeSync(", "sync.(*RWMutex).")
	cancel()
	err := answeredWhileHeld(t, conn, "a create whose subscribe waits for nats.go's lock as its caller cancels it", call)
	var unsent notSent
	if !errors.Is(err, context.Canceled) || !errors.As(err, &unsent) || create.Open() {
		t.Errorf("the create answered %v, not sent: %t, open: %t, want its caller's cancel, true and false: nothing was published", err, errors.As(err, &unsent), create.Open())
	}
	release()
	if reached := requestsReached(t, conn, responder, counted); reached != 0 {
		t.Errorf("%d request(s) reached the subject, want none: the create ended before its publish", reached)
	}
}

func TestACallWithABoundEndsWhileNatsLockIsHeld(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	rooms, err := NewRooms(client, [][]byte{make([]byte, 32)})
	if err != nil {
		t.Fatalf("make the rooms on the client: %v", err)
	}
	consumers := sessionConsumersOn(client, 0, nil)
	const session = "ses_detach_lock_held"
	if _, err := consumers.Ensure(testwait.Context(t), session, []string{contracts.LegacyAgentSubject(session)}, 0); err != nil {
		t.Fatalf("ensure the session's consumer: %v", err)
	}
	pull := pullSession(t, consumers, session)
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	rows := []struct {
		what string
		call func() error
		want error
	}{
		{what: "Rooms.Request", want: context.Canceled, call: func() error {
			_, err := rooms.Request(ctx, roomStateSubject, []byte("query"), RoomQueueBound{Messages: 8, Bytes: 1 << 20}, func(RoomMessage) bool { return true })
			return err
		}},
		{what: "SessionPull.Detach", want: context.Canceled, call: func() error { return pull.Detach(ctx) }},
		{what: "SubscribeAccepted", want: context.DeadlineExceeded, call: func() error {
			const subject = "lock.held.accepted"
			current := func() *nats.Conn { return conn }
			_, err := (&Client{requestWait: heldBound}).SubscribeAccepted(context.Background(), current, subject, func() (*nats.Subscription, error) {
				return conn.SubscribeSync(subject)
			})
			return err
		}},
	}
	release := hold.HoldWriteLockUnfrozen(t, conn)
	calls := make([]heldCall, len(rows))
	for i, row := range rows {
		calls[i] = startHeldCall(row.call)
	}
	testwait.Eventually(t, "Rooms.Request to read its connection, past its check of its context", func() bool {
		return len(goroutinetest.Running("bus.(*Rooms).prepareSend")) > 0
	})
	cancel()
	for i, row := range rows {
		if err := answeredWhileHeld(t, conn, row.what, calls[i]); !errors.Is(err, row.want) {
			t.Errorf("%s answered %v while nats.go's lock was held, want %v", row.what, err, row.want)
		}
	}
	release()
	if err := pull.Detach(testwait.Context(t)); err != nil {
		t.Errorf("a later Detach answered %v, want the end of the drain that the first one left behind", err)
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

func TestALockHeldSizeCheckGivesItsLimitReadConnLockWait(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	if client.ConnectedConn() != conn {
		t.Fatal("UNKNOWN: the client reads no connected connection, or another than its own")
	}
	maxPayload := conn.MaxPayload()
	if cached := client.maxPayload.Load(); cached != maxPayload {
		t.Fatalf("UNKNOWN: the cached limit is %d, want the server's, %d", cached, maxPayload)
	}
	item := contracts.Envelope{
		EventID:        "event",
		Source:         "agent",
		SourceEventID:  "source-event",
		Topic:          "notifications.team.lock-held-too-large",
		DedupeKey:      "publish.lock-held-too-large",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "a message past the max payload",
		Payload:        strings.Repeat("p", int(maxPayload)),
		TraceID:        "trace",
	}
	release := hold.HoldWriteLockUnfrozen(t, conn)
	call := startHeldCall(func() error { return client.TooLargeToPublish(item) })
	err := answeredWhileHeld(t, conn, "the size check while a write holds the lock", call)
	release()
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("size check while the lock was held = %v, want ErrTooLarge from the cached limit", err)
	}
	if err := client.TooLargeToPublish(item); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("control: size check after release = %v, want ErrTooLarge", err)
	}
}

func TestALockHeldCallMadeWhileItsConnectionIsDownAnswersTheLossAtOnce(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	unowned := testnats.Connect(t, hold.URL(), func(o *nats.Options) error {
		o.AllowReconnect = true
		o.MaxReconnect = -1
		o.ReconnectWait = 50 * time.Millisecond
		o.ReconnectBufSize = -1
		return nil
	})
	stored := contracts.LegacyAgentSubject(fmt.Sprintf("ses_lock_held_down_%d", time.Now().UnixNano()))
	var bucketCalls atomic.Int64
	calls := map[string]func(ctx context.Context) error{
		"StartRequestStoredWithin": func(ctx context.Context) error {
			_, err := client.StartRequestStoredWithin(ctx, stored, contracts.Envelope{EventID: "evt-lock-held-down", Topic: stored}, "lock-held-down", Keep{})
			return err
		},
		"HandoverSuccessors": func(ctx context.Context) error {
			_, err := client.HandoverSuccessors(ctx, "ses_lock_held_down")
			return err
		},
		"UpdateExistingConsumer": func(ctx context.Context) error {
			_, err := client.UpdateExistingConsumer(ctx, Stream, nats.ConsumerConfig{Durable: "lock-held-down"})
			return err
		},
		"Bounded": func(ctx context.Context) error {
			_, _, err := Bounded(ctx, unowned, func() (struct{}, error) {
				bucketCalls.Add(1)
				return struct{}{}, nil
			})
			return err
		},
		"RequestConfirmedMsgOnConn": func(ctx context.Context) error {
			_, err := RequestConfirmedMsgOnConn(ctx, unowned, &nats.Msg{Subject: stored, Data: []byte("{}")})
			return err
		},
	}
	names := []string{"StartRequestStoredWithin", "HandoverSuccessors", "UpdateExistingConsumer", "Bounded", "RequestConfirmedMsgOnConn"}

	for _, c := range []*nats.Conn{conn, unowned} {
		reconnecting := c.StatusChanged(nats.RECONNECTING)
		defer c.RemoveStatusListener(reconnecting)
		if c == conn {
			hold.Cut()
			t.Cleanup(hold.Restore)
		}
		if c.Status() != nats.RECONNECTING {
			testwait.Receive(t, "each connection to report RECONNECTING once the proxy cut it", reconnecting)
		}
	}

	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
			defer cancel()
			before := bucketCalls.Load()
			err := testnats.Answers(t, name+" made under a held lock while its connection is down", func() error {
				return calls[name](WithLockHeld(ctx))
			})[0]
			if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) {
				t.Errorf("%s made under a held lock while its connection was down answered %v (unsent: %t), want ErrRequestLostWithConnection, unsent", name, err, RequestUnsent(err))
			}
			if n := bucketCalls.Load() - before; n != 0 {
				t.Errorf("%s made under a held lock while its connection was down called its call %d time(s), want none", name, n)
			}
			unheldCtx, cancelUnheld := context.WithTimeout(context.Background(), heldBound)
			defer cancelUnheld()
			unheld := testnats.Answers(t, name+" made with no lock held while its connection is down", func() error {
				return calls[name](unheldCtx)
			})[0]
			if !errors.Is(unheld, ErrReconnecting) || !errors.Is(unheld, context.DeadlineExceeded) || errors.Is(unheld, ErrRequestLostWithConnection) {
				t.Errorf("control: %s made with no lock held while its connection was down answered %v, want its ctx's end while it waited for the connection", name, unheld)
			}
		})
	}
	hold.Restore()
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the client's connection to reconnect once the proxy was restored", conn.IsConnected)
}

func TestALockHeldCallOnAClosedUnownedConnectionAnswersNatsClose(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{testnats.URL(t)}, answered(t, WithStreamSubjectsRefresh(time.Hour))...)
	if err != nil {
		t.Fatalf("connect the handle's client: %v", err)
	}
	conn := client.Connection()
	streams, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open the jetstream context: %v", err)
	}
	kv := NewKeyValue(namedBucket{name: "lock-held-closed"}, nil, streams)
	closeClient(t, client)
	if clientOwning(conn) != nil {
		t.Fatal("control: a closed client still owns its connection, so this row does not read the no-owner wait")
	}

	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	var calls int
	_, answeredCall, err := BoundedOn(WithLockHeld(ctx), kv, func() (struct{}, error) {
		calls++
		return struct{}{}, conn.Flush()
	})
	if calls != 1 {
		t.Fatalf("the call ran %d times, want once: a closed connection has no reconnect to wait for", calls)
	}
	if !errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the call on the closed connection answered %v (answered %t), want nats.go's close answer, not the loss", err, answeredCall)
	}
}

func TestALockHeldCallOnAReplacedConnectionAnswersItsClientsLoss(t *testing.T) {
	t.Parallel()
	relay := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{relay.URL()}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	kv := lostReplyBucket(t, client)
	replaced := client.Connection()
	replaced.Close()
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the client to replace its closed connection",
		func() bool { return client.Connected() && client.Connection() != replaced })

	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	_, answeredCall, err := BoundedOn(WithLockHeld(ctx), kv, func() (nats.KeyValueEntry, error) { return kv.Get("key") })
	if answeredCall || !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("a marked call on the handle of the replaced connection answered %v (answered %t), want the loss, unsent, and not nats.ErrConnectionClosed", err, answeredCall)
	}
	if !Reconnected(ctx, err) {
		t.Fatalf("Reconnected did not match %v, so the loss names no client and its caller reads it as lasting", err)
	}
	fresh := lostReplyBucket(t, client)
	if _, _, err := BoundedOn(WithLockHeld(ctx), fresh, func() (nats.KeyValueEntry, error) { return fresh.Get("key") }); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("a marked call on a handle of the client's connection answered %v, want the bucket's own answer", err)
	}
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
