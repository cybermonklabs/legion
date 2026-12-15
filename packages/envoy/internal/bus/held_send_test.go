package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldAnswerWithin is how long after nats.go's connection lock is held a call made under a lock of
// its caller's (WithLockHeld) may take to answer: the bound of a read or a send before its publish,
// ConnLockWait, and heldMargin past it.
const heldAnswerWithin = ConnLockWait + heldMargin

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
	at      time.Time
	err     error
}

// takeLockOnce returns a seam that takes conn's connection lock the first time it runs and hands
// the take to the row on taken. The take is released at the test's end too, so a row that gave up
// before it read the take leaves nats.go's lock to nobody.
func takeLockOnce(t *testing.T, hold *testnats.HandshakeHold, conn *nats.Conn, taken chan<- lockTake) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			release, err := hold.TakeWriteLock(conn)
			if release != nil {
				t.Cleanup(release)
			}
			taken <- lockTake{release: release, at: time.Now(), err: err}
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

// answeredWhileHeld waits for answer within heldAnswerWithin of take, and fails the row unless the
// call answered then, nats.go's lock still held.
func answeredWhileHeld(t *testing.T, conn *nats.Conn, take lockTake, what string, answer <-chan error) error {
	t.Helper()
	guard := time.NewTimer(time.Until(take.at.Add(heldAnswerWithin)))
	defer guard.Stop()
	select {
	case err := <-answer:
		testnats.RequireLockHeld(t, conn)
		return err
	case <-guard.C:
		t.Fatalf("%s gave no answer within %s of nats.go's connection lock being held: it waited for the lock with its caller's lock held", what, heldAnswerWithin)
	}
	return nil
}

// noAnswerWhileHeld fails the row when answer comes within heldAnswerWithin of take: the call waits
// for nats.go's lock, as the row says it must.
func noAnswerWhileHeld(t *testing.T, take lockTake, what string, answer <-chan error) {
	t.Helper()
	guard := time.NewTimer(time.Until(take.at.Add(heldAnswerWithin)))
	defer guard.Stop()
	select {
	case err := <-answer:
		t.Fatalf("%s answered %v while nats.go's connection lock was held, want it waiting for the lock", what, err)
	case <-guard.C:
	}
}

// A request whose caller holds a lock across it (WithLockHeld) answers the loss, unsent, within
// ConnLockWait of the moment nats.go's connection lock holds its send before the publish, while the
// lock is still held, and publishes nothing: its inbox's subscribe and its reads of the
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
// The controls: the same request made with no lock held waits for nats.go's lock while it is held,
// and answers the responder's answer once it is let go, so the held lock is what the row reads; and
// on the commit before the held send, each held request waits for the lock and the row fails at its
// bound.
func TestALockHeldRequestAnswersTheLossUnsentWhileNatsLockHoldsItsSendBeforeItsPublish(t *testing.T) {
	// Not parallel: each answer has a wall-clock bound, ConnLockWait and heldMargin.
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
				answer := make(chan error, 1)
				go func() { answer <- f.call(WithLockHeld(ctx)) }()
				take := receiveTake(t, taken, answer)
				err := answeredWhileHeld(t, conn, take, f.name+" made under a held lock", answer)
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
		reply := make(chan *nats.Msg, 1)
		answer := make(chan error, 1)
		go func() {
			msg, err := client.requestConfirmed(ctx, subject, []byte("{}"))
			reply <- msg
			answer <- err
		}()
		take := receiveTake(t, taken, answer)
		noAnswerWhileHeld(t, take, "requestConfirmed made with no lock held", answer)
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
// answers within heldAnswerWithin of the take, the lock still held. Every inbox is gone once the
// lock is let go.
//
// The controls: a requestConfirmed made with no lock held, its reply in its inbox too, gives no
// answer while the lock is held, and answers the responder's answer once it is let go; and on the
// commit before the held send each request made under a held lock unsubscribes on its goroutine and
// the row fails at its bound.
func TestALockHeldRequestEndsItsInboxOffItsGoroutineAfterAReply(t *testing.T) {
	// Not parallel: each answer has a wall-clock bound, ConnLockWait and heldMargin.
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
	held := WithLockHeld(ctx)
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
	go func() {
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
	taken := time.Now()
	letGo()
	go func() {
		_, err := forward.Wait()
		answers <- answer{what: "PendingForward.Wait", err: err}
	}()
	guard := time.NewTimer(time.Until(taken.Add(heldAnswerWithin)))
	defer guard.Stop()
	got := map[string]answer{}
	for len(got) < 3 {
		select {
		case a := <-answers:
			if a.what == "requestConfirmed with no lock held" {
				t.Fatalf("control: %s answered %v while nats.go's lock was held, want it waiting for the lock to end its inbox", a.what, a.err)
			}
			got[a.what] = a
		case <-guard.C:
			t.Fatalf("only %d of the 3 requests made under a held lock answered within %s of nats.go's lock being held: the others ended their inbox on their goroutine", len(got), heldAnswerWithin)
		}
	}
	testnats.RequireLockHeld(t, conn)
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
// (WithLockHeld) answers the loss, unsent, and makes no request: within ConnLockWait of nats.go's
// connection lock being held, when the read of its connection's watch (watchConnectionWithin) or of
// its status before the send waits for that lock, and at once when it reads its connection down.
// Each read is given ConnLockWait (readHeldWithin), and a request on a connection it read down is
// not made, since nothing but ctx would bound its own wait for the lock.
//
// The controls: with no lock held, the same request under a ctx that ends after heldBound waits for
// the held lock and answers ctx's end, ErrReconnecting, not the loss; and on the commit before the
// held send, each held request waits to its ctx, and the one on a connection read down is made and
// answers nats.go's refusal.
func TestALockHeldRequestWithoutAdmissionAnswersTheLossWhenItsReadsWaitForNatsLock(t *testing.T) {
	// Not parallel: each answer has a wall-clock bound, ConnLockWait and heldMargin.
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
		take := lockTake{at: time.Now()}
		ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
		defer cancel()
		answer := make(chan error, 1)
		go func() {
			_, err := RequestOnConnectionWithoutWait(WithLockHeld(ctx), client, request)
			answer <- err
		}()
		err := answeredWhileHeld(t, conn, take, "a request without admission whose watch waits for nats.go's lock", answer)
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
		answer := make(chan error, 1)
		go func() {
			_, err := RequestOnConnectionWithoutWait(WithLockHeld(ctx), client, request)
			answer <- err
		}()
		take := receiveTake(t, taken, answer)
		err := answeredWhileHeld(t, conn, take, "a request without admission whose status read waits for nats.go's lock", answer)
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
		err := testnats.AnswersWithin(t, heldBound+heldMargin, "a request without admission made with no lock held", func() error {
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
		err := testnats.AnswersWithin(t, heldAnswerWithin, "a request without admission made under a held lock while its connection is down", func() error {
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
// connection lock, answers the loss, unsent, within ConnLockWait twice over: its read of whether the
// connection is closed (unsentAtLoss) is given ConnLockWait (readHeldWithin), and the request's
// wait for the connection that follows answers the loss at once (connForRequest).
//
// The control is the commit before the held send: the read waits for the held handshake, and the
// row fails at its bound.
func TestALockHeldRequestWhoseConnectionDroppedBeforeItsSendAnswersTheLoss(t *testing.T) {
	// Not parallel: the answer has a wall-clock bound, ConnLockWait and heldMargin.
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
	answer := make(chan error, 1)
	go func() {
		_, err := client.LastStoredMessage(WithLockHeld(ctx), stored)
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
	wentOn := time.Now()
	release()
	guard := time.NewTimer(2*ConnLockWait + heldMargin)
	defer guard.Stop()
	select {
	case err := <-answer:
		testnats.RequireLockHeld(t, conn)
		if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) {
			t.Errorf("the read whose connection dropped before its send answered %v (unsent: %t) %s after it went on, want ErrRequestLostWithConnection, unsent", err, RequestUnsent(err), time.Since(wentOn))
		}
	case <-guard.C:
		t.Fatalf("the read whose connection dropped before its send gave no answer within %s while a handshake held nats.go's lock", 2*ConnLockWait+heldMargin)
	}
	releaseUntilConnected(t, hold, conn)
}

// A call whose caller holds a lock across it (WithLockHeld) made while its connection is down sends
// nothing and answers the loss, unsent, within ConnLockWait, on every path that waited for the
// connection whatever the mark: a stored forward (StartRequestStoredWithin), a read of a role's
// handover successors (HandoverSuccessors), dispatch's update of an existing consumer
// (UpdateExistingConsumer), a bucket call on a connection no client owns (Bounded) and a request on
// one (RequestConfirmedMsgOnConn), whose loss names no client.
//
// Each call is a subtest of its own, with its own control: each call made with no lock held under
// a ctx that ends after heldBound waits for the connection and answers ctx's end, ErrReconnecting,
// not the loss. On the commit before these gates, every subtest fails at its bound, where a run of
// the five together would stop at the first (testnats.AnswersWithin) and leave the other four's
// gates unproven.
func TestALockHeldCallMadeWhileItsConnectionIsDownAnswersTheLossAtOnce(t *testing.T) {
	// Not parallel: each answer has a wall-clock bound, ConnLockWait and heldMargin.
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

	// One subtest per call, each with its own answer and its own control: a run of all five
	// together stops at the first that does not answer (testnats.AnswersWithin), so a control of
	// the run would show the gate of one call alone.
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
			defer cancel()
			before := bucketCalls.Load()
			err := testnats.AnswersWithin(t, heldAnswerWithin, name+" made under a held lock while its connection is down", func() error {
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
			unheld := testnats.AnswersWithin(t, heldBound+heldMargin, name+" made with no lock held while its connection is down", func() error {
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
