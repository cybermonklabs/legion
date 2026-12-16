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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// holdLockWait marks ctx so that each bound of ConnLockWait a call under it arms (lockWaitContext)
// starts to run only once letGo is called: the row's setup meets no such bound however long a
// loaded machine takes over it, so the call cannot answer the loss before the row holds what the
// bound must end, and the row lets the bounds run once it does. ranOut receives once for each bound
// that has run out since, as far as its room goes. The bounds are let go at the test's end too.
func holdLockWait(t *testing.T, ctx context.Context) (held context.Context, letGo func(), ranOut <-chan struct{}) {
	release, ran := make(chan struct{}), make(chan struct{}, 16)
	var once sync.Once
	letGo = func() { once.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	hold := &lockWaitHold{release: release, ranOut: func() {
		select {
		case ran <- struct{}{}:
		default:
		}
	}}
	return context.WithValue(ctx, lockWaitKey{}, hold), letGo, ran
}

// lockWaitHeldForGood marks ctx so that no bound of ConnLockWait a call under it arms ever runs out
// (lockWaitContext): for a row whose call must reach a later step however long a loaded machine
// takes, and which proves no such bound.
func lockWaitHeldForGood(ctx context.Context) context.Context {
	return context.WithValue(ctx, lockWaitKey{}, &lockWaitHold{})
}

// A bound of ConnLockWait that its call cancelled before the bound's expiry reports no run-out,
// however the cancel, the release and the expiry fall (lockWaitHold.run): the gate row takes the
// first run-out it is told of for the held send's own, so a call's earlier bound, cancelled once
// its read answered, must not stand in for it. The row arms many bounds under one hold whose expiry
// has already come due, cancels each, lets them go, and only then lets their waits start (starts),
// so each wait finds its release, its cancel and its expiry all ready at once, as a wait the
// scheduler kept from running past each of them would. It waits until every bound's wait has ended
// and requires that none reported a run-out. Beside them one bound is left running: it must run
// out and report it, which shows the row can see a run-out at all.
//
// The control is run taking a ready release and a ready expiry for the bound's end without reading
// the cancel again: a select picks among ready cases at random, so each cancelled bound then
// reports a run-out one time in four, and the row, which arms enough bounds that none doing so has
// no chance worth naming, fails.
func TestALockWaitBoundCancelledBeforeItsExpiryReportsNoRunOut(t *testing.T) {
	t.Parallel()
	const cancelled = 256
	due := make(chan time.Time)
	close(due)
	release, starts := make(chan struct{}), make(chan struct{})
	var ranOut, ended atomic.Int64
	hold := &lockWaitHold{release: release, expiry: due, starts: starts,
		ranOut: func() { ranOut.Add(1) },
		ended:  func() { ended.Add(1) },
	}
	ctx := context.WithValue(context.Background(), lockWaitKey{}, hold)
	for range cancelled {
		_, cancel := lockWaitContext(ctx)
		cancel()
	}
	live, stop := lockWaitContext(ctx)
	defer stop()
	close(release)
	close(starts)
	testwait.Until(t, "the wait of every bound to end", func() (int64, bool) {
		n := ended.Load()
		return n, n == cancelled+1
	})
	if live.Err() == nil {
		t.Fatal("control: the bound left running did not run out once its expiry was due")
	}
	if n := ranOut.Load(); n != 1 {
		t.Fatalf("%d bound(s) reported a run-out, want 1: the bound left running, and none of the %d cancelled before their expiry", n, cancelled)
	}
}

// rowCallKey marks the context of a row's own call, so a seam every confirmed publish of the client
// runs (beforeConfirmedPublish) acts on that call alone.
type rowCallKey struct{}

// answeringSubject subscribes, on a connection of its own, a responder that answers each request on
// a fresh subject with "answer", and beside it a sync subscription that counts every request that
// reached the subject (requestsReached).
func answeringSubject(t *testing.T, what string) (subject string, responder *nats.Conn, counted *nats.Subscription) {
	t.Helper()
	responder = testnats.Connect(t, testnats.URL(t))
	subject = fmt.Sprintf("held-send.%s.%d", what, time.Now().UnixNano())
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

// receiveTake waits for the seam's take of the lock (takeLockOnce), reading answer beside it: a call
// that answered before its seam took the lock fails the row as a control.
func receiveTake(t *testing.T, taken <-chan lockTake, answer <-chan error) lockTake {
	t.Helper()
	select {
	case take := <-taken:
		if take.err != nil {
			t.Fatalf("the seam could not take nats.go's connection lock: %v", take.err)
		}
		t.Cleanup(take.release)
		return take
	case err := <-answer:
		t.Fatalf("control: the call answered %v before its seam took nats.go's connection lock", err)
	case <-testwait.Context(t).Done():
		t.Fatal("control: gave up waiting for the seam to take nats.go's connection lock")
	}
	return lockTake{}
}

// answeredWhileHeld lets the call's held bounds run (letGo, holdLockWait; nil for a call whose ctx
// holds none) and waits for answer, with no bound of its own, failing the row unless the call
// answered with nats.go's lock still held. The row holds that lock until it has read the answer, so
// a call that waits for the lock gives no answer here, and its row gives up where every wait does
// (testwait).
func answeredWhileHeld(t *testing.T, conn *nats.Conn, letGo func(), what string, answer <-chan error) error {
	t.Helper()
	if letGo != nil {
		letGo()
	}
	err := testwait.Receive(t, what+" to answer while nats.go's connection lock is held", answer)
	testnats.RequireLockHeld(t, conn)
	return err
}

// waitsForConnLock waits until the goroutine id names is parked taking nats.go's connection lock:
// its trace is parked on a lock of package sync (a writer of a sync.RWMutex waits on that mutex's
// own sync.Mutex while another writer holds it) in a frame of sync.RWMutex's, under a frame of
// nats.go's, which a trace names with the dot of the module's last element escaped
// (natsFrame). A call made with no lock held can answer only once it has that lock, so while the
// row holds it this is the proof that such a call gives no answer, read from the state that would
// let it answer rather than from a span.
func waitsForConnLock(t *testing.T, id *atomic.Uint64, what string) {
	t.Helper()
	testwait.Until(t, what+" to wait for nats.go's connection lock", func() (string, bool) {
		header := fmt.Sprintf("goroutine %d [", id.Load())
		for _, trace := range goroutinetest.Traces() {
			if !strings.HasPrefix(trace, header) {
				continue
			}
			state, _, _ := strings.Cut(trace, "\n")
			return state, id.Load() != 0 && strings.Contains(state, "[sync.") &&
				strings.Contains(trace, "sync.(*RWMutex).") && strings.Contains(trace, natsFrame)
		}
		return "no such goroutine", false
	})
}

// natsFrame opens the name of a function of nats.go's in a goroutine trace: the runtime escapes the
// dot of the module path's last element ("nats.go") in the names it prints.
const natsFrame = "github.com/nats-io/nats%2ego."

// A request whose caller holds a lock across it (WithLockHeld) answers the loss, unsent, once its
// bound of ConnLockWait runs out while nats.go's connection lock holds its send before the publish,
// with the lock still held, and publishes nothing: its inbox's subscribe and its reads of the
// connection's state before the publish run on a goroutine of their own, which it waits for within
// ConnLockWait (heldSend). Each request form is held in each place: requestConfirmed,
// RequestCore and LastStoredMessage (the kept-role sweep's lane-head read) in their subscribe, which
// the row holds from the hook that runs as the send begins (beforeRequestSend); those three and a
// stored forward (StartRequestStoredWithin) in their read of the connection's state right before the
// publish, which the row holds from the hook that runs as the confirmed publish begins
// (beforeConfirmedPublish). A seam takes the lock as a write that does not drain holds it, on a
// connection that stays connected, so no report of a loss ends the wait. Once the lock is let go the
// held send ends its inbox, and nothing reached the responder's subject and the stream holds no copy
// of the forward.
//
// The row holds each request's bounds until its seam holds the lock (holdLockWait), so no bound can
// run out on a step before it however slow the machine, and then lets them run; it waits for the
// answer with no bound of its own, and requires the lock still held once it came.
//
// The controls: the same request made with no lock held is parked taking nats.go's lock while it is
// held (waitsForConnLock), and answers the responder's answer once it is let go, so the held lock is
// what the row reads; and a held send whose bound never runs out waits for the lock, and the row
// gives up waiting for its answer.
func TestALockHeldRequestAnswersTheLossUnsentWhileNatsLockHoldsItsSendBeforeItsPublish(t *testing.T) {
	t.Parallel()
	var beforeSend atomic.Pointer[func()]
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour), withBeforeRequestSend(func() {
		if hook := beforeSend.Swap(nil); hook != nil {
			(*hook)()
		}
	}))
	t.Cleanup(func() { client.beforeConfirmedPublish.Store(nil) })
	conn := client.Connection()
	subject, responder, counted := answeringSubject(t, "before-publish")
	stored := contracts.LegacyAgentSubject(fmt.Sprintf("ses_held_send_before_publish_%d", time.Now().UnixNano()))
	before := conn.NumSubscriptions()

	type form struct {
		name    string
		call    func(ctx context.Context) error
		counted bool
	}
	forms := []form{
		{name: "requestConfirmed", counted: true, call: func(ctx context.Context) error {
			_, err := client.requestConfirmed(ctx, subject, []byte("{}"))
			return err
		}},
		{name: "RequestCore", counted: true, call: func(ctx context.Context) error {
			_, err := client.RequestCore(ctx, subject, conn.NewInbox(), nil)
			return err
		}},
		{name: "LastStoredMessage", call: func(ctx context.Context) error {
			_, err := client.LastStoredMessage(ctx, stored)
			return err
		}},
	}
	forward := form{name: "StartRequestStoredWithin", call: func(ctx context.Context) error {
		_, err := client.StartRequestStoredWithin(ctx, stored, contracts.Envelope{EventID: "evt-held-send-before-publish", Topic: stored}, "held-send-before-publish", Keep{})
		return err
	}}
	places := []struct {
		name  string
		arm   func(seam func())
		forms []form
	}{
		{name: "subscribe", arm: func(seam func()) { beforeSend.Store(&seam) }, forms: forms},
		{name: "state_read", arm: func(seam func()) {
			begins := func(watched context.Context) {
				if watched.Value(rowCallKey{}) != nil {
					seam()
				}
			}
			client.beforeConfirmedPublish.Store(&begins)
		}, forms: append(slices.Clone(forms), forward)},
	}
	for _, place := range places {
		for _, f := range place.forms {
			t.Run(place.name+"/"+f.name, func(t *testing.T) {
				taken := make(chan lockTake, 1)
				place.arm(takeLockOnce(t, hold, conn, taken))
				ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), rowCallKey{}, true), ownWait(t))
				defer cancel()
				held, letGo, _ := holdLockWait(t, ctx)
				answer := make(chan error, 1)
				go func() { answer <- f.call(WithLockHeld(held)) }()
				take := receiveTake(t, taken, answer)
				err := answeredWhileHeld(t, conn, letGo, f.name+" made under a held lock", answer)
				if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) {
					t.Errorf("%s answered %v (unsent: %t) while nats.go's lock held its send before the publish, want ErrRequestLostWithConnection, unsent", f.name, err, RequestUnsent(err))
				}
				take.release()
				testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the held send's inbox to be gone once the lock was let go",
					func() bool { return conn.NumSubscriptions() == before })
				if f.counted {
					if reached := requestsReached(t, conn, responder, counted); reached != 0 {
						t.Errorf("%s answered unsent and %d request(s) reached the responder's subject", f.name, reached)
					}
				}
			})
		}
	}
	t.Run("no_lock_held_control", func(t *testing.T) {
		taken := make(chan lockTake, 1)
		seam := takeLockOnce(t, hold, conn, taken)
		beforeSend.Store(&seam)
		ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
		defer cancel()
		var caller atomic.Uint64
		reply := make(chan *nats.Msg, 1)
		answer := make(chan error, 1)
		go func() {
			caller.Store(goroutinetest.ID())
			msg, err := client.requestConfirmed(ctx, subject, []byte("{}"))
			reply <- msg
			answer <- err
		}()
		take := receiveTake(t, taken, answer)
		waitsForConnLock(t, &caller, "requestConfirmed made with no lock held")
		take.release()
		if err := testwait.Receive(t, "the request made with no lock held to answer once the lock was let go", answer); err != nil {
			t.Fatalf("control: the request made with no lock held answered %v once the lock was let go, want the responder's answer", err)
		}
		if msg := <-reply; msg == nil || string(msg.Data) != "answer" {
			t.Fatalf("control: the request made with no lock held answered %v, want the responder's answer", msg)
		}
		if reached := requestsReached(t, conn, responder, counted); reached != 1 {
			t.Fatalf("control: %d request(s) reached the responder's subject, want the one made with no lock held", reached)
		}
	})
	readCtx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	if _, err := client.LastStoredMessage(readCtx, stored); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Errorf("the stream answered %v for the forward's subject, want no copy (nats.ErrMsgNotFound): a forward answered unsent was stored", err)
	}
}

// A request whose caller holds a lock across it (WithLockHeld) and whose reply came over a live link
// ends its reply inbox off its goroutine, so it answers while nats.go's connection lock is held:
// LastStoredMessage (the kept-role sweep's lane-head read), RequestCore and a stored forward's Wait
// (StartRequestStoredWithin). The unsubscribe of the inbox waits for that lock, and a write that does
// not drain holds it with no report of a loss, so the life the inbox was subscribed in is still the
// connection's when the reply is taken (endReplies).
//
// The row stores the forward, whose acknowledgement it waits to find in the forward's inbox, then
// sends the read of that copy and the core request to a responder; both stop as their wait for the
// reply begins (replyWaitBegins). Once each reply is in its inbox, the row takes nats.go's lock on
// the connection, which stays connected, lets the requests go on and calls the forward's Wait. Each
// answers with the lock still held: the row waits for the three answers with no bound of its own.
// No bound of ConnLockWait of the requests ever runs out (lockWaitHeldForGood): none is what the row
// proves, and none may answer the loss on a step a loaded machine makes slow. Every inbox is gone
// once the lock is let go.
//
// The controls: a requestConfirmed made with no lock held, its reply in its inbox too, is parked
// taking nats.go's lock to end its inbox while the lock is held (waitsForConnLock), and answers the
// responder's answer once it is let go; and a request made under a held lock that ends its inbox on
// its goroutine waits for the lock, and the row gives up waiting for its answer.
func TestALockHeldRequestEndsItsInboxOffItsGoroutineAfterAReply(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	subject, responder, _ := answeringSubject(t, "inbox-end")
	stored := contracts.LegacyAgentSubject(fmt.Sprintf("ses_held_send_inbox_end_%d", time.Now().UnixNano()))
	before := conn.NumSubscriptions()

	waiting := make(chan struct{}, 3)
	goOn := make(chan struct{})
	var letGoOnce sync.Once
	letGo := func() { letGoOnce.Do(func() { close(goOn) }) }
	t.Cleanup(letGo)
	replyWait := func() {
		waiting <- struct{}{}
		<-goOn
	}
	client.replyWaitBegins.Store(&replyWait)
	t.Cleanup(func() { client.replyWaitBegins.Store(nil) })

	type answer struct {
		what string
		data string
		err  error
	}
	answers := make(chan answer, 4)
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	held := WithLockHeld(lockWaitHeldForGood(ctx))
	forward, err := client.StartRequestStoredWithin(held, stored, contracts.Envelope{EventID: "evt-held-send-inbox-end", Topic: stored}, "held-send-inbox-end", Keep{})
	if err != nil {
		t.Fatalf("control: the forward's send answered %v, want it sent", err)
	}
	testwait.WithinPolling(t, 30*time.Second, time.Millisecond, "the stream's acknowledgement to reach the forward's inbox",
		func() bool {
			pending, _, _ := forward.replies.Pending()
			return pending > 0
		})
	go func() {
		msg, err := client.LastStoredMessage(held, stored)
		answers <- answer{what: "LastStoredMessage", data: msg.Subject, err: err}
	}()
	go func() {
		msg, err := client.RequestCore(held, subject, conn.NewInbox(), nil)
		answers <- answer{what: "RequestCore", data: replyData(msg), err: err}
	}()
	var unheldCaller atomic.Uint64
	go func() {
		unheldCaller.Store(goroutinetest.ID())
		msg, err := client.requestConfirmed(ctx, subject, []byte("{}"))
		answers <- answer{what: "requestConfirmed with no lock held", data: replyData(msg), err: err}
	}()
	for range 3 {
		select {
		case <-waiting:
		case a := <-answers:
			t.Fatalf("control: %s answered %v before its wait for the reply began", a.what, a.err)
		case <-testwait.Context(t).Done():
			t.Fatal("control: gave up waiting for the requests to begin their waits for the reply")
		}
	}
	// The server sends the client the stream's answer and the responder's answers before it answers
	// the flushes below.
	if err := responder.Flush(); err != nil {
		t.Fatalf("control: flush the responder: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("control: flush the client's connection: %v", err)
	}

	release := hold.HoldWriteLockUnfrozen(t, conn)
	letGo()
	go func() {
		_, err := forward.Wait()
		answers <- answer{what: "PendingForward.Wait", err: err}
	}()
	got := map[string]answer{}
	for len(got) < 3 {
		a := testwait.Receive(t, fmt.Sprintf("the requests made under a held lock to answer while nats.go's connection lock is held (%d of 3 answered)", len(got)), answers)
		if a.what == "requestConfirmed with no lock held" {
			t.Fatalf("control: %s answered %v while nats.go's lock was held, want it waiting for the lock to end its inbox", a.what, a.err)
		}
		got[a.what] = a
	}
	testnats.RequireLockHeld(t, conn)
	waitsForConnLock(t, &unheldCaller, "the request made with no lock held, its reply taken,")
	if a := got["LastStoredMessage"]; a.err != nil || a.data != stored {
		t.Errorf("LastStoredMessage whose reply was in its inbox answered %v (subject %q), want the forward's copy on %s", a.err, a.data, stored)
	}
	if a := got["RequestCore"]; a.err != nil || a.data != "answer" {
		t.Errorf("RequestCore whose reply was in its inbox answered %v (%q), want the responder's answer", a.err, a.data)
	}
	if err := got["PendingForward.Wait"].err; err != nil {
		t.Errorf("PendingForward.Wait whose acknowledgement was in its inbox answered %v, want nil", err)
	}

	release()
	unheld := testwait.Receive(t, "the request made with no lock held to answer once the lock was let go", answers)
	if unheld.err != nil || unheld.data != "answer" {
		t.Errorf("control: the request made with no lock held answered %v (%q), want the responder's answer", unheld.err, unheld.data)
	}
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "every request's inbox to be gone once the lock was let go",
		func() bool { return conn.NumSubscriptions() == before })
}

// replyData is msg's data, or "" for no message.
func replyData(msg *nats.Msg) string {
	if msg == nil {
		return ""
	}
	return string(msg.Data)
}

// A request without admission (RequestOnConnectionWithoutWait, the request dispatch's lease-held
// reads and the taken-role handover's TakeoverRecords make) whose caller holds a lock across it
// (WithLockHeld) answers the loss, unsent, and makes no request: once its bound of ConnLockWait
// runs out while nats.go's connection lock is held, with the lock still held, when the read of its
// connection's watch (watchConnectionWithin) or of its status before the send waits for that lock,
// and at once when it reads its connection down. Each read is given ConnLockWait
// (readHeldWithin), and a request on a connection it read down is not made, since nothing but ctx
// would bound its own wait for the lock. Each answer is waited for with no bound of the row's own;
// the status read's row holds the request's bounds until its seam holds the lock (holdLockWait), so
// the watch's read before it cannot run out on a loaded machine.
//
// The controls: with no lock held, the same request under a ctx that ends after heldBound waits for
// the held lock and answers ctx's end, ErrReconnecting, not the loss; and on the commit before the
// held send, each held request waits to its ctx, and the one on a connection read down is made and
// answers nats.go's refusal.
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
	request := func(ctx context.Context) (*nats.StreamInfo, error) {
		calls.Add(1)
		return client.JS().StreamInfo(Stream, nats.Context(ctx))
	}

	t.Run("watch_read", func(t *testing.T) {
		calls.Store(0)
		release := hold.HoldWriteLockUnfrozen(t, conn)
		ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
		defer cancel()
		answer := make(chan error, 1)
		go func() {
			_, err := RequestOnConnectionWithoutWait(WithLockHeld(ctx), client, request)
			answer <- err
		}()
		err := answeredWhileHeld(t, conn, nil, "a request without admission whose watch waits for nats.go's lock", answer)
		if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || calls.Load() != 0 {
			t.Errorf("the request answered %v (unsent: %t) after %d request(s), want ErrRequestLostWithConnection, unsent, and none", err, RequestUnsent(err), calls.Load())
		}
		release()
	})
	t.Run("status_read", func(t *testing.T) {
		calls.Store(0)
		taken := make(chan lockTake, 1)
		seam := takeLockOnce(t, hold, conn, taken)
		beforeSend.Store(&seam)
		ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
		defer cancel()
		held, letGo, _ := holdLockWait(t, ctx)
		answer := make(chan error, 1)
		go func() {
			_, err := RequestOnConnectionWithoutWait(WithLockHeld(held), client, request)
			answer <- err
		}()
		take := receiveTake(t, taken, answer)
		err := answeredWhileHeld(t, conn, letGo, "a request without admission whose status read waits for nats.go's lock", answer)
		if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || calls.Load() != 0 {
			t.Errorf("the request answered %v (unsent: %t) after %d request(s), want ErrRequestLostWithConnection, unsent, and none", err, RequestUnsent(err), calls.Load())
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
		ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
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

// A request whose caller holds a lock across it (WithLockHeld) and whose connection's life ended
// between its wait for the connection and its send, while a reconnect's handshake holds nats.go's
// connection lock, answers the loss, unsent, once two bounds of ConnLockWait have run out, with the
// handshake still holding that lock: its read of whether the connection is closed (unsentAtLoss) is
// given ConnLockWait (readHeldWithin), and the request's wait for the connection that follows
// answers the loss at once (connForRequest). The row holds the request's bounds until the
// handshake holds the lock and the request has gone on (holdLockWait), so its reads before its send
// cannot run out on a loaded machine, and waits for the answer with no bound of its own.
//
// The control is the commit before the held send: the read waits for the held handshake, and the
// row gives up waiting for its answer.
func TestALockHeldRequestWhoseConnectionDroppedBeforeItsSendAnswersTheLoss(t *testing.T) {
	t.Parallel()
	atHook, goOn := make(chan struct{}), make(chan struct{})
	var armed atomic.Bool
	var letGo sync.Once
	release := func() { letGo.Do(func() { close(goOn) }) }
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour), withBeforeRequestSend(func() {
		if armed.CompareAndSwap(true, false) {
			close(atHook)
			<-goOn
		}
	}))
	// A row that gives up before it releases the hook leaves no request parked in it.
	t.Cleanup(release)
	conn := client.Connection()
	stored := contracts.LegacyAgentSubject(fmt.Sprintf("ses_held_send_dropped_%d", time.Now().UnixNano()))
	armed.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	held, letBoundsGo, _ := holdLockWait(t, ctx)
	answer := make(chan error, 1)
	go func() {
		_, err := client.LastStoredMessage(WithLockHeld(held), stored)
		answer <- err
	}()
	select {
	case <-atHook:
	case err := <-answer:
		t.Fatalf("control: the read answered %v before its send began", err)
	case <-testwait.Context(t).Done():
		t.Fatal("control: gave up waiting for the read's send to begin")
	}
	life := lifeOf(conn).current()
	hold.HoldReconnectUntilEnded(t, conn)
	testwait.Receive(t, "the connection's life to end at the drop", life)
	release()
	err := answeredWhileHeld(t, conn, letBoundsGo, "the read whose connection dropped before its send, while a handshake holds nats.go's lock,", answer)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) {
		t.Errorf("the read whose connection dropped before its send answered %v (unsent: %t), want ErrRequestLostWithConnection, unsent", err, RequestUnsent(err))
	}
	releaseUntilConnected(t, hold, conn)
}

// A call whose caller holds a lock across it (WithLockHeld) made while its connection is down sends
// nothing and answers the loss, unsent, at once, on every path that waited for the connection
// whatever the mark: a stored forward (StartRequestStoredWithin), a read of a role's handover
// successors (HandoverSuccessors), dispatch's update of an existing consumer
// (UpdateExistingConsumer), a bucket call on a connection no client owns (Bounded) and a request on
// one (RequestConfirmedMsgOnConn), whose loss names no client. Its read of the connection's status
// reads it down, or, while a reconnect attempt holds nats.go's lock, runs out its bound of
// ConnLockWait, and either answers the loss; so the row waits for each answer with no bound of its
// own, and reads the answer's class, which a call that waited for the connection does not give
// before its ctx's end.
//
// Each call is a subtest of its own, with its own control: each call made with no lock held under
// a ctx that ends after heldBound waits for the connection and answers ctx's end, ErrReconnecting,
// not the loss. On the commit before these gates, each call waits for the connection to its ctx's
// end, and its subtest fails at the class of that answer.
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
	stored := contracts.LegacyAgentSubject(fmt.Sprintf("ses_held_send_down_%d", time.Now().UnixNano()))
	var bucketCalls atomic.Int64
	calls := map[string]func(ctx context.Context) error{
		"StartRequestStoredWithin": func(ctx context.Context) error {
			_, err := client.StartRequestStoredWithin(ctx, stored, contracts.Envelope{EventID: "evt-held-send-down", Topic: stored}, "held-send-down", Keep{})
			return err
		},
		"HandoverSuccessors": func(ctx context.Context) error {
			_, err := client.HandoverSuccessors(ctx, "ses_held_send_down")
			return err
		},
		"UpdateExistingConsumer": func(ctx context.Context) error {
			_, err := client.UpdateExistingConsumer(ctx, Stream, nats.ConsumerConfig{Durable: "held-send-down"})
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
			ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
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
