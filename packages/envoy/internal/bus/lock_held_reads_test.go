// Calls made under their caller's lock (WithLockHeld, or on a client that answers every loss at
// once): each read of nats.go's state on their way to their send is given ConnLockWait, and their
// waits for their connection answer the loss at once while it is down.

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
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldCallWindow is the context a row gives a call made under its caller's lock while nats.go's
// connection lock is held. It is far past ConnLockWait, the bound each of the call's reads of
// nats.go's state is given, so the call answers well inside it; a call whose read waits for the
// lock instead answers this context's end, within seconds, and the row reads that end.
const heldCallWindow = 15 * time.Second

// heldCallTries is how many times a row makes a call before it reaches its seam. Each read such a
// call makes is given ConnLockWait, and on a loaded machine a read before the seam can run out on a
// lock nobody holds and answer the loss, unsent, before the seam runs: a false "down" the bound
// accepts (connForRequest). The row makes the call again then.
const heldCallTries = 3

// answeringSubject subscribes, on a connection of its own, a responder that answers each request on
// a fresh subject with "answer", and beside it a sync subscription that counts every request that
// reached the subject (requestsReached).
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

// requestsReached is how many requests had reached the subject counted counts (answeringSubject)
// by the time everything conn sent before the call has: conn's flush returns once the server has
// taken and routed each of conn's earlier publishes, and the responder's once the server has sent
// the responder each one routed to it.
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

// lockTake is a seam's take of nats.go's connection lock (HandshakeHold.TakeWriteLock), made on a
// goroutine of the code under test and handed to the row, which fails on its error.
type lockTake struct {
	release func()
	err     error
}

// takeLockOnce returns a seam that takes conn's connection lock the first time it runs and hands
// the take to the row on taken. Its cleanup is registered here, on the test's goroutine, before the
// seam can run: it lets go of a lock the seam took, and a seam that takes the lock once the test
// has ended lets go of it at once, so a row that gave up before it read the take, or before its seam
// ran, leaves nats.go's lock to nobody.
func takeLockOnce(t *testing.T, hold *testnats.HandshakeHold, conn *nats.Conn, taken chan<- lockTake) func() {
	var (
		once    sync.Once
		mu      sync.Mutex
		ended   bool
		release func()
	)
	t.Cleanup(func() {
		mu.Lock()
		ended = true
		letGo := release
		mu.Unlock()
		if letGo != nil {
			letGo()
		}
	})
	return func() {
		once.Do(func() {
			letGo, err := hold.TakeWriteLock(conn)
			mu.Lock()
			over := ended
			if !over {
				release = letGo
			}
			mu.Unlock()
			if over {
				if letGo != nil {
					letGo()
				}
				err = errors.New("the row had ended before its seam took nats.go's connection lock")
			}
			taken <- lockTake{release: letGo, err: err}
		})
	}
}

// heldCall is a call a row runs on a goroutine of its own: the channel it answers on, and that
// goroutine's id, by which answeredWhileHeld reads the goroutine's state.
type heldCall struct {
	answer <-chan error
	id     uint64
}

// startHeldCall runs call on a goroutine of its own.
func startHeldCall(call func() error) heldCall {
	answer, started := make(chan error, 1), make(chan uint64, 1)
	go func() {
		started <- goroutinetest.ID()
		answer <- call()
	}()
	return heldCall{answer: answer, id: <-started}
}

// reachSeam starts call with a seam that arm arms, which returns the channel the seam reports on,
// and returns the seam's report and the call once the seam has reported. The seam runs on the
// call's goroutine and reports before the call goes on, so a call that has answered either ran its
// seam, whose report is then ready beside the answer and is taken with the answer kept for the row,
// or never will. A call that answered without running its seam, with the loss, unsent, was answered
// by a read before its seam that ran out its bound on a free lock (heldCallTries): the row logs it
// and makes the call again with a seam armed again. Any other such answer fails the row.
func reachSeam[T any](t *testing.T, arm func() <-chan T, call func() error) (T, heldCall) {
	t.Helper()
	for try := 1; ; try++ {
		reached := arm()
		started := startHeldCall(call)
		select {
		case report := <-reached:
			return report, started
		case err := <-started.answer:
			select {
			case report := <-reached:
				kept := make(chan error, 1)
				kept <- err
				return report, heldCall{answer: kept, id: started.id}
			default:
			}
			if try < heldCallTries && errors.Is(err, ErrRequestLostWithConnection) && RequestUnsent(err) {
				t.Logf("try %d answered %v without running its seam: a read before the seam ran out its bound of ConnLockWait on a free lock; making the call again", try, err)
				continue
			}
			t.Fatalf("control: the call answered %v without running its seam", err)
		case <-testwait.Context(t).Done():
			t.Fatal("control: gave up waiting for the call to reach its seam")
		}
	}
}

// heldTake is reachSeam for a seam that takes conn's connection lock the first time it runs
// (takeLockOnce), which set installs where the code under test runs it. It fails the row on the
// take's error and lets the lock go at the test's end.
func heldTake(t *testing.T, hold *testnats.HandshakeHold, conn *nats.Conn, set func(seam func()), call func() error) (lockTake, heldCall) {
	t.Helper()
	take, started := reachSeam(t, func() <-chan lockTake {
		taken := make(chan lockTake, 1)
		set(takeLockOnce(t, hold, conn, taken))
		return taken
	}, call)
	if take.err != nil {
		t.Fatalf("the seam could not take nats.go's connection lock: %v", take.err)
	}
	t.Cleanup(take.release)
	return take, started
}

// answeredWhileHeld waits for call's answer with no bound of its own and requires nats.go's
// connection lock on conn still held once it came. It fails the row at once if the call's own
// goroutine parks taking that lock instead (parkedOnConnLock): such a read has no bound but
// nats.go's and would answer only once the row lets the lock go.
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

// parkedOnConnLock reports whether the goroutine id names is parked taking nats.go's connection
// lock: its state is a wait on a lock of package sync, under a frame of sync.RWMutex's and one of
// nats.go's, which a trace names with the dot of the module's last element escaped (natsFrame).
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

// natsFrame opens the name of a function of nats.go's in a goroutine trace: the runtime escapes the
// dot of the module path's last element ("nats.go") in the names it prints.
const natsFrame = "github.com/nats-io/nats%2ego."

// A request without admission (RequestOnConnectionWithoutWait, the read the taken-role handover's
// TakeoverRecords and Dispatch's lease-held reads make) whose caller holds a lock across it answers
// the loss, unsent, and makes no request: once its bound of ConnLockWait runs out while nats.go's
// connection lock is held, with the lock still held and its ctx still running, when the read of its
// connection's watch (watchConnectionWithin) or of its status before the send waits for that lock;
// and at once when it reads its connection down. Each read is given ConnLockWait
// (readHeldWithin), and a request on a connection it read down is not made, since nothing but ctx
// would bound its own wait for the lock. The watch's read is held for a caller that marks its ctx
// (WithLockHeld) and for a client that answers every loss at once with no mark (withLossAtOnce).
//
// The control is the same request made with no lock held under a ctx that ends after heldBound:
// it waits for the held lock and answers ctx's end, ErrReconnecting, not the loss. On main each held
// read is bounded by ctx alone and answers its end, ErrReconnecting, after heldCallWindow; and the
// request on a connection read down is made and answers nats.go's refusal.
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
				release := form.hold.HoldWriteLockUnfrozen(t, held)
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
				release()
			})
		}
	})
	t.Run("status_read", func(t *testing.T) {
		calls.Store(0)
		ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
		defer cancel()
		take, call := heldTake(t, hold, conn, func(seam func()) { beforeSend.Store(&seam) }, func() error {
			_, err := RequestOnConnectionWithoutWait(WithLockHeld(ctx), client, request)
			return err
		})
		err := answeredWhileHeld(t, conn, "a request without admission whose status read waits for nats.go's lock", call)
		if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || calls.Load() != 0 || ctx.Err() != nil {
			t.Errorf("the request answered %v (unsent: %t, ctx: %v) after %d request(s), want ErrRequestLostWithConnection, unsent, while ctx runs, and none", err, RequestUnsent(err), ctx.Err(), calls.Load())
		}
		take.release()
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

// A request on a connection no client owns (RequestConfirmedMsgOnConn) under its caller's lock
// (WithLockHeld) answers the loss, unsent and naming no client, once its bound of ConnLockWait runs
// out while nats.go's connection lock holds its watch of the connection, with the lock still held,
// and sends nothing: the watch's reads of the connection's life and reconnect count (watchUnowned)
// are given ConnLockWait (readHeldWithin). The row takes the lock as the watch's read begins
// (heldStateReadBegins), once the wait before it has read the connection up (awaitConnectedFor),
// on a connection that stays connected.
//
// On main the watch is read within ctx alone (readWithin): it waits for the lock until
// heldCallWindow ends and answers that end, ErrReconnecting.
func TestALockHeldRequestOnAnUnownedConnectionAnswersTheLossWhenItsWatchWaitsForNatsLock(t *testing.T) {
	// Not parallel: it sets heldStateReadBegins, a hook of the whole package.
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	unowned := testnats.Connect(t, hold.URL())
	subject, responder, counted := answeringSubject(t, "unowned-watch")
	t.Cleanup(func() { heldStateReadBegins.Store(nil) })

	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	take, call := heldTake(t, hold, unowned, func(seam func()) {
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
	err := answeredWhileHeld(t, unowned, "a request on a connection no client owns whose watch waits for nats.go's lock", call)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || ctx.Err() != nil {
		t.Errorf("the request on a connection no client owns answered %v (unsent: %t, ctx: %v) while nats.go's lock held its watch, want ErrRequestLostWithConnection, unsent, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	take.release()
	if reached := requestsReached(t, unowned, responder, counted); reached != 0 {
		t.Errorf("the request answered unsent and %d request(s) reached the responder's subject", reached)
	}
}

// A request whose answer is an error it names while nats.go's connection lock is held, its ctx
// still running, names it once its bound of ConnLockWait runs out, with the lock still held: the
// read of the connection's state that names the error (namedOn) is given ConnLockWait
// (namedHeldOn), and a read that has not answered by then names the error one made while nats.go
// reconnects the connection, with the error kept in the chain. The bound covers a request whose
// caller marks its ctx (WithLockHeld) and every request of a client that answers every loss at
// once, with no mark (withLossAtOnce).
//
// The request goes to a subject nothing subscribes, so the server answers it with no responders.
// The row takes the lock as the request's wait for its reply begins (replyWaitBegins), once the
// publish's flush has answered, which the server sends after that answer, so the answer is already
// in the inbox: the wait takes it with the lock held (nats.ErrNoResponders), and the request then
// names that error.
//
// On main the error is named within ctx alone (namedOn): the read waits for the lock until
// heldCallWindow ends, and the row fails at its check that ctx still runs.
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
			take, call := heldTake(t, hold, conn, func(seam func()) { client.replyWaitBegins.Store(&seam) }, func() error {
				_, err := client.requestConfirmed(form.mark(ctx), fmt.Sprintf("lock-held.no-responders.%d", time.Now().UnixNano()), []byte("{}"))
				return err
			})
			err := answeredWhileHeld(t, conn, "a request whose error is named while nats.go's lock is held", call)
			if !errors.Is(err, nats.ErrNoResponders) || !errors.Is(err, ErrReconnecting) || ctx.Err() != nil {
				t.Errorf("the request answered %v (ctx: %v) while nats.go's lock held the read that names its error, want nats.ErrNoResponders named as made while nats.go reconnects, while ctx runs", err, ctx.Err())
			}
			take.release()
		})
	}
}

// An update of an existing consumer (UpdateExistingConsumer) under its caller's lock
// (WithLockHeld) answers the loss, unsent, once its bound of ConnLockWait runs out while nats.go's
// connection lock holds its read of the server's version, with the lock still held, and sends
// nothing: the read is given ConnLockWait (readHeldWithin). The row takes the lock as that read
// begins (heldStateReadBegins), once the wait before it has read the connection up
// (connForRequest), on a connection that stays connected.
//
// On main the version is read on the caller's goroutine with no bound but nats.go's: the call parks
// taking the lock, and the row fails there (answeredWhileHeld).
func TestALockHeldConsumerUpdateAnswersTheLossWhenItsVersionReadWaitsForNatsLock(t *testing.T) {
	// Not parallel: it sets heldStateReadBegins, a hook of the whole package.
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	t.Cleanup(func() { heldStateReadBegins.Store(nil) })

	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	take, call := heldTake(t, hold, conn, func(seam func()) {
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
	take.release()
}

// A request whose caller holds a lock across it (WithLockHeld) and whose connection's life ended
// between its wait for the connection and its send, while a reconnect's handshake holds nats.go's
// connection lock, answers the loss, unsent, with the handshake still holding that lock and its ctx
// still running: its read of whether the connection is closed (unsentAtLoss) is given ConnLockWait
// (readHeldWithin), and the request's wait for the connection that follows answers the loss at once
// (connForRequest). The request is the stored read the kept-role sweep makes (LastStoredMessage).
// The row holds the read as its send begins (beforeRequestSend), drops the connection and holds its
// reconnect's handshake, and lets the read go once the connection's life has ended.
//
// On main the closed read is bounded by ctx alone (readWithin): it waits for the held handshake until
// heldCallWindow ends and answers that end, ErrReconnecting.
func TestALockHeldRequestWhoseConnectionDroppedBeforeItsSendAnswersTheLoss(t *testing.T) {
	t.Parallel()
	// pause is one arming of the hook: at closes as the read's send begins, and release lets the
	// read go on, once however often it is called.
	type pause struct {
		at, goOn chan struct{}
		release  func()
	}
	var armed atomic.Pointer[pause]
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour), withBeforeRequestSend(func() {
		if p := armed.Swap(nil); p != nil {
			close(p.at)
			<-p.goOn
		}
	}))
	conn := client.Connection()
	stored := contracts.LegacyAgentSubject(fmt.Sprintf("ses_lock_held_dropped_%d", time.Now().UnixNano()))
	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	var current *pause
	_, call := reachSeam(t, func() <-chan struct{} {
		p := &pause{at: make(chan struct{}), goOn: make(chan struct{})}
		p.release = sync.OnceFunc(func() { close(p.goOn) })
		// A row that gives up before it lets the read go leaves no request parked in the hook.
		t.Cleanup(p.release)
		current = p
		armed.Store(p)
		return p.at
	}, func() error {
		_, err := client.LastStoredMessage(WithLockHeld(ctx), stored)
		return err
	})
	life := lifeOf(conn).current()
	hold.HoldReconnectUntilEnded(t, conn)
	testwait.Receive(t, "the connection's life to end at the drop", life)
	current.release()
	err := answeredWhileHeld(t, conn, "the read whose connection dropped before its send, while a handshake holds nats.go's lock,", call)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || ctx.Err() != nil {
		t.Errorf("the read whose connection dropped before its send answered %v (unsent: %t, ctx: %v), want ErrRequestLostWithConnection, unsent, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	releaseUntilConnected(t, hold, conn)
}

// A size check of an envelope past the cached limit (TooLargeToPublish) made under its caller's
// lock (WithLockHeld) refuses nothing once its read of the connection's advertised limit has run
// out its bound of ConnLockWait while a write holds nats.go's connection lock, with the lock still
// held and its ctx still running: the read is given ConnLockWait (advertisedMaxPayload,
// readHeldWithin), as the check before a stored publish of such a caller gives it
// (checkEnvelopePayload). The check before the send still refuses whatever this lets through. The
// control: once the lock is free, the same check refuses the envelope as too large.
//
// On main the read is bounded by ctx alone (readWithin): it waits for the lock until heldCallWindow
// ends, and the row fails at its check that ctx still runs.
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
	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	marked := WithLockHeld(ctx)
	release := hold.HoldWriteLockUnfrozen(t, conn)
	call := startHeldCall(func() error { return client.TooLargeToPublish(marked, item) })
	err := answeredWhileHeld(t, conn, "the size check of a caller holding a lock", call)
	release()
	if err != nil || ctx.Err() != nil {
		t.Fatalf("the size check of a caller holding a lock, its limit read unanswered, answered %v (ctx: %v), want no refusal while ctx runs", err, ctx.Err())
	}
	if err := client.TooLargeToPublish(marked, item); !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) {
		t.Fatalf("control: the size check of a caller holding a lock once the lock is free = %v, want an ErrRefused naming ErrTooLarge", err)
	}
}

// A call whose caller holds a lock across it (WithLockHeld) made while its connection is down sends
// nothing and answers the loss, unsent, at once, on every path that waited for the connection
// whatever the mark: a stored forward (StartRequestStoredWithin), a read of a role's handover
// successors (HandoverSuccessors), Dispatch's update of an existing consumer
// (UpdateExistingConsumer), a bucket call on a connection no client owns (Bounded) and a request on
// one (RequestConfirmedMsgOnConn), whose loss names no client. Its read of the connection's status
// reads it down, or, while a reconnect attempt holds nats.go's lock, runs out its bound of
// ConnLockWait, and either answers the loss; so the row waits for each answer with no bound of its
// own, and reads the answer's class, which a call that waited for the connection does not give.
//
// Each call is a subtest of its own, with its own control: the call made with no lock held under a
// ctx that ends after heldBound waits for the connection and answers ctx's end, ErrReconnecting,
// not the loss. On main each marked call waits for the connection until heldCallWindow ends, and its
// subtest fails at the class of that answer.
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

// lockHeldBoundedOn is BoundedOn under its caller's lock (WithLockHeld), made again while it answers
// a loss that Reconnected does not read as its client's, up to heldCallTries times: the wait before
// the call reads the status of a connection no client owns within ConnLockWait
// (awaitConnectedFor), and on a loaded machine that read can run out on a lock nobody holds and
// answer a loss naming no client, which the closed and replaced connections' rows must not read.
func lockHeldBoundedOn[T any](t *testing.T, ctx context.Context, kv KeyValue, call func() (T, error)) (T, bool, error) {
	t.Helper()
	for try := 1; ; try++ {
		value, answered, err := BoundedOn(WithLockHeld(ctx), kv, call)
		if try < heldCallTries && !answered && errors.Is(err, ErrRequestLostWithConnection) && !Reconnected(ctx, err) {
			t.Logf("try %d answered %v, a loss naming no client, without its call: the wait's read ran out its bound of ConnLockWait on a free lock; making the call again", try, err)
			continue
		}
		return value, answered, err
	}
}

// A call under its caller's lock (WithLockHeld) on a bucket handle whose connection no client owns
// and nats.go has closed starts: the wait before it answers the loss at once only for a connection
// nats.go is connecting or reconnecting (awaitConnectedFor), and the call fails with nats.go's own
// close answer, nats.ErrConnectionClosed, as an unmarked call's does. A closed connection no client
// owns has no reconnect to wait for, and a wait that answered the loss with no client would take
// the close away from the handle's own naming (watchedOn, lostIfClosed). It passes on main, whose
// wait starts the call on a closed connection too: it is the control of the wait's no-owner rule.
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
	_, answeredCall, err := lockHeldBoundedOn(t, ctx, kv, func() (struct{}, error) {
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

// A call under its caller's lock on a bucket handle of a connection its running client replaced,
// which nats.go closed, answers that client's loss, unsent, as an unmarked call on that handle does
// (watchedOn, TestAReadAnsweredForItsConnectionsCloseBeforeTheLifeEndsIsLost): the wait before it
// lets a closed connection through (awaitConnectedFor), so the call is made and nats.go's close
// answer is named by the handle's own client. A loss that named no client would leave Reconnected
// reporting false, and the caller would read a connection it can still use as gone for good. It
// passes on main too: it is the control of the wait's no-owner rule.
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
	_, answeredCall, err := lockHeldBoundedOn(t, ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get("key") })
	if answeredCall || !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("a marked call on the handle of the replaced connection answered %v (answered %t), want the loss, unsent, and not nats.ErrConnectionClosed", err, answeredCall)
	}
	if !Reconnected(ctx, err) {
		t.Fatalf("Reconnected did not match %v, so the loss names no client and its caller reads it as lasting", err)
	}
	fresh := lostReplyBucket(t, client)
	if _, _, err := lockHeldBoundedOn(t, ctx, fresh, func() (nats.KeyValueEntry, error) { return fresh.Get("key") }); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("a marked call on a handle of the client's connection answered %v, want the bucket's own answer", err)
	}
}

// A request under its caller's lock (WithLockHeld) answers the loss, unsent, once its bound of
// ConnLockWait runs out while nats.go's connection lock holds its read of the connection's state
// right before its publish, with the lock still held and its ctx still running, and publishes
// nothing: the read is given ConnLockWait (publishConfirmedWith). The row takes the lock as the
// confirmed publish begins (beforeConfirmedPublish), once the request has subscribed its inbox, on
// a connection that stays connected.
//
// On main the read is bounded by ctx alone (observeWithin): it waits for the lock until
// heldCallWindow ends and answers that end, ErrReconnecting.
func TestALockHeldRequestGivesItsReadBeforeThePublishConnLockWait(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	subject, responder, counted := answeringSubject(t, "before-publish")
	t.Cleanup(func() { client.beforeConfirmedPublish.Store(nil) })
	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	take, call := heldTake(t, hold, conn, func(seam func()) {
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
	take.release()
	if reached := requestsReached(t, conn, responder, counted); reached != 0 {
		t.Errorf("the request answered unsent and %d request(s) reached the responder's subject", reached)
	}
}

// A consumer call under its caller's lock (WithLockHeld) on a client with a marker gate
// (requestGated) answers the loss, unsent, once its bound of ConnLockWait runs out while nats.go's
// connection lock holds the gate's read of the connection's status, with the lock still held and
// its ctx still running, and subscribes and publishes nothing: the gate is read before the inbox is
// subscribed, and its read is given ConnLockWait (markerUnreadWithin). The gate is open for the
// connection, so the read is made. The row takes the lock as the send begins (beforeRequestSend), on
// a connection that stays connected.
//
// On main the inbox is subscribed on the caller's goroutine before the gate is read, and the
// subscribe parks taking nats.go's lock; the row fails there (answeredWhileHeld).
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
	take, call := heldTake(t, hold, conn, func(seam func()) { beforeSend.Store(&seam) }, func() error {
		_, err := client.requestGated(WithLockHeld(ctx), &nats.Msg{Subject: subject, Data: []byte("{}")})
		return err
	})
	err := answeredWhileHeld(t, conn, "a gated request whose marker read waits for nats.go's lock", call)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || errors.Is(err, ErrMarkerUnread) || ctx.Err() != nil {
		t.Errorf("the gated request answered %v (unsent: %t, ctx: %v) while nats.go's lock held its marker read, want ErrRequestLostWithConnection, unsent, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	take.release()
	if reached := requestsReached(t, conn, responder, counted); reached != 0 {
		t.Errorf("the gated request answered unsent and %d request(s) reached the responder's subject", reached)
	}
}
