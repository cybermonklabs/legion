package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	heldBound  = 300 * time.Millisecond
	heldMargin = 700 * time.Millisecond
	waitEnded  = "bus: NATS is reconnecting: context deadline exceeded"
)

type heldRow struct {
	what string
	run  func() error
	want string
}

func atBound(what, want string, call func(context.Context) error) heldRow {
	return heldRow{what: what, want: want, run: func() error {
		began := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), heldBound)
		defer cancel()
		err := call(ctx)
		if took := time.Since(began); took < heldBound {
			return fmt.Errorf("%w, after %s, before its bound of %s: it did not wait for the connection within its bound", err, took, heldBound)
		}
		return err
	}}
}

func answerByName(t *testing.T, hold *testnats.HandshakeHold, conn *nats.Conn, rows []heldRow) {
	t.Helper()
	calls := make([]func() error, len(rows))
	for i, row := range rows {
		calls[i] = row.run
	}
	attempt := hold.Attempts()
	answers := testnats.AnswersWithin(t, heldBound+heldMargin, "a call during the held handshake", calls...)
	if after := hold.Attempts(); after != attempt {
		t.Fatalf("the calls answered only after %d more handshake attempt(s) had reached the hold: they waited out the attempt held when they began", after-attempt)
	}
	testnats.RequireLockHeld(t, conn)
	for i, err := range answers {
		if !errors.Is(err, ErrReconnecting) || !errors.Is(err, context.DeadlineExceeded) || err.Error() != rows[i].want {
			t.Errorf("%s answered %v during the held handshake, want %q", rows[i].what, err, rows[i].want)
		}
	}
}

func releaseUntilConnected(t *testing.T, hold *testnats.HandshakeHold, conn *nats.Conn) {
	t.Helper()
	hold.Release()
	untilReconnected(t, conn)
}

func untilReconnected(t *testing.T, conn *nats.Conn) {
	t.Helper()
	testwait.Until(t, "the connection to reconnect once the hold was released (the last read is its status)",
		func() (nats.Status, bool) { status := conn.Status(); return status, status == nats.CONNECTED })
}

func untilSubscriptions(t *testing.T, conn *nats.Conn, before int, what string) {
	t.Helper()
	testwait.Until(t, what+" (the last read is the connection's subscription count)",
		func() (int, bool) { n := conn.NumSubscriptions(); return n, n == before })
}

func TestSubscriptionAcceptanceAnswersAtItsBoundDuringAHeldHandshake(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	hold.HoldReconnectUntilEnded(t, conn)
	answers := hold.AnswersWithinAttempt(t, conn, "subscription acceptance during a held handshake", func() error {
		ctx, cancel := context.WithTimeout(context.Background(), heldBound)
		defer cancel()
		sub, err := client.SubscribeAccepted(ctx, client.Connection, "accepted.after.handshake", func() (*nats.Subscription, error) {
			return conn.SubscribeSync("accepted.after.handshake")
		})
		if sub != nil {
			_ = sub.Unsubscribe()
		}
		return err
	})
	if err := answers[0]; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("subscription acceptance during the held handshake = %v, want its deadline", err)
	}
	releaseUntilConnected(t, hold, conn)
	sub, err := client.SubscribeAccepted(testwait.Context(t), client.Connection, "accepted.after.handshake", func() (*nats.Subscription, error) {
		return conn.SubscribeSync("accepted.after.handshake")
	})
	if err != nil {
		t.Fatalf("subscription acceptance after the handshake = %v, want success", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := conn.Publish("accepted.after.handshake", []byte("after")); err != nil {
		t.Fatal(err)
	}
	message, err := sub.NextMsgWithContext(testwait.Context(t))
	if err != nil || string(message.Data) != "after" {
		t.Fatalf("accepted subscription after the handshake = %v, %v, want the published message", message, err)
	}
}

func untilPending(t *testing.T, sub *nats.Subscription, what string) {
	t.Helper()
	testwait.Until(t, what+" (the last read is how many messages the inbox held)", func() (int, bool) {
		pending, _, _ := sub.Pending()
		return pending, pending > 0
	})
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each answer has a wall-clock bound, heldBound and heldMargin.
func TestABoundedCallAnswersAtItsBoundDuringAHeldHandshake(t *testing.T) {
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	runs := func(t *testing.T, when string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), heldBound)
		defer cancel()
		ran, answered, err := Bounded(ctx, conn, func() (bool, error) { return true, nil })
		if !ran || !answered || err != nil {
			t.Fatalf("control: a call bounded at %s %s ran (%t) and was answered (%t) with %v, want it run and answered nil", heldBound, when, ran, answered, err)
		}
	}
	runs(t, "before the hold")

	hold.HoldReconnect(t, conn)
	var started atomic.Int64
	call := func() (struct{}, error) {
		started.Add(1)
		return struct{}{}, nil
	}
	unanswered := func(_ struct{}, answered bool, err error) error {
		if answered {
			return fmt.Errorf("an answered call, with %v", err)
		}
		return err
	}
	ended, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	answerByName(t, hold, conn, []heldRow{
		atBound(fmt.Sprintf("Bounded under a ctx bounded at %s", heldBound), waitEnded, func(ctx context.Context) error {
			return unanswered(Bounded(ctx, conn, call))
		}),
		{what: "Bounded under a ctx that had ended", want: waitEnded, run: func() error {
			return unanswered(Bounded(ended, conn, call))
		}},
		{what: "endedUnsent under a ctx that had ended", want: waitEnded, run: func() error {
			return endedUnsent(ended, conn)
		}},
	})
	if n := started.Load(); n != 0 {
		t.Fatalf("%d call(s) made during the held handshake started, want none", n)
	}

	releaseUntilConnected(t, hold, conn)
	runs(t, "once the hold was released")
	if n := started.Load(); n != 0 {
		t.Fatalf("%d call(s) made during the held handshake started after the hold's release, want none", n)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each answer has a wall-clock bound, heldBound and heldMargin.
func TestAClientsWaitForItsConnectionAnswersAtItsBoundDuringAHeldHandshake(t *testing.T) {
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	consumers := sessionConsumersOn(client, 0, nil)
	subject := KeptRoleSubject(fmt.Sprintf("held-handshake-%d", time.Now().UnixNano()))
	var published atomic.Int64
	publish := func(msg *nats.Msg) error {
		published.Add(1)
		return conn.PublishMsg(msg)
	}
	answers := func(t *testing.T, when string) {
		t.Helper()
		ctx := testnats.Context(t)
		if err := client.ensureConnWithContext(ctx); err != nil {
			t.Fatalf("control: the wait for the connection %s answered %v, want nil", when, err)
		}
		if _, err := client.LastStoredMessage(ctx, subject); !errors.Is(err, nats.ErrMsgNotFound) {
			t.Fatalf("control: the read of a subject the stream holds nothing on %s answered %v, want nats.ErrMsgNotFound", when, err)
		}
		if err := client.publishConfirmed(ctx, conn, &nats.Msg{Subject: "held-handshake.control", Data: []byte("{}")}, conn.PublishMsg); err != nil {
			t.Fatalf("control: a core publish %s answered %v, want nil", when, err)
		}
		if _, err := consumers.streamState(ctx); err != nil {
			t.Fatalf("control: a read of the stream's state %s answered %v, want nil", when, err)
		}
	}
	answers(t, "before the hold")

	hold.HoldReconnect(t, conn)
	answerByName(t, hold, conn, []heldRow{
		atBound("ensureConnWithContext", waitEnded, client.ensureConnWithContext),
		atBound("LastStoredMessage", waitEnded, func(ctx context.Context) error {
			_, err := client.LastStoredMessage(ctx, subject)
			return err
		}),
		atBound("publishConfirmed", waitEnded, func(ctx context.Context) error {
			return client.publishConfirmed(ctx, conn, &nats.Msg{Subject: "held-handshake.held", Data: []byte("{}")}, publish)
		}),
		atBound("SessionConsumers.streamState", "bus: "+ErrReconnecting.Error(), func(ctx context.Context) error {
			_, err := consumers.streamState(ctx)
			return err
		}),
	})
	if n := published.Load(); n != 0 {
		t.Fatalf("the core publish made during the held handshake was called %d time(s), want none", n)
	}

	releaseUntilConnected(t, hold, conn)
	answers(t, "once the hold was released")
	if n := published.Load(); n != 0 {
		t.Fatalf("the core publish made during the held handshake was called %d time(s) after the hold's release, want none", n)
	}
}

// answers at its bound. SubOKForTest and a recovery's subscriptionsHealthy each read the
// connection's status, which waits for nats.go's lock, and neither holds the client's lock across
// that read.
//
//nolint:paralleltest // each answer has a wall-clock bound, heldBound and heldMargin.
func TestAClientsStateReadsHoldNoLockOfItsOwnDuringAHeldHandshake(t *testing.T) {
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	if !client.Connected() || !client.subscriptionsHealthy(context.Background()) {
		t.Fatal("control: before the hold the client reads its connection as not live")
	}

	hold.HoldReconnect(t, conn)
	reads := []struct {
		what string
		read func() bool
	}{
		{what: "SubOKForTest", read: client.SubOKForTest},
		{what: "subscriptionsHealthy", read: func() bool { return client.subscriptionsHealthy(context.Background()) }},
	}
	readAnswers := make(chan string, len(reads))
	for _, r := range reads {
		go func() {
			r.read()
			readAnswers <- r.what
		}()
	}
	stillWaiting := func(when string) {
		t.Helper()
		select {
		case what := <-readAnswers:
			t.Fatalf("control: %s answered %s, while the handshake was held: it did not wait for nats.go's lock", what, when)
		default:
		}
	}
	testnats.RequireLockHeld(t, conn)
	stillWaiting("before the sends began")

	var started atomic.Int64
	subject := KeptRoleSubject(fmt.Sprintf("held-handshake-reads-%d", time.Now().UnixNano()))
	answerByName(t, hold, conn, []heldRow{
		atBound("ensureConnWithContext", waitEnded, client.ensureConnWithContext),
		atBound("Bounded on the connection Connection reads", waitEnded, func(ctx context.Context) error {
			_, answered, err := Bounded(ctx, client.Connection(), func() (struct{}, error) {
				started.Add(1)
				return struct{}{}, nil
			})
			if answered {
				return fmt.Errorf("an answered call, with %v", err)
			}
			return err
		}),
		atBound("LastStoredMessage", waitEnded, func(ctx context.Context) error {
			_, err := client.LastStoredMessage(ctx, subject)
			return err
		}),
	})
	stillWaiting("before the sends had answered")
	if n := started.Load(); n != 0 {
		t.Fatalf("the Bounded call made during the held handshake started %d time(s), want none", n)
	}

	releaseUntilConnected(t, hold, conn)
	for range reads {
		testwait.Receive(t, "control: a read of the client's connection state to answer after the hold's release", readAnswers)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each answer has a wall-clock bound, heldBound and heldMargin.
func TestARequestWhoseContextEndedIsNamedWithinItDuringAHeldHandshake(t *testing.T) {
	const key = "never-written"
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	kv, err := EnsureKeyValue(testwait.Context(t), client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: "held-handshake-leader-read"})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	ended, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	named := "bus: " + ErrReconnecting.Error()
	rows := []heldRow{
		{what: "StreamInfo with nats.Context", want: named, run: func() error {
			_, err := client.JS().StreamInfo(Stream, nats.Context(ended))
			return err
		}},
		{what: "StreamInfo through requestsUnder", want: named, run: func() error {
			_, err := requestsUnder(ended, client.JS()).StreamInfo(Stream)
			return err
		}},
		{what: "GetFromLeader", want: fmt.Sprintf("read key %s of KV bucket %s from its stream's leader: %s", key, kv.Bucket(), named), run: func() error {
			_, err := kv.GetFromLeader(ended, key)
			return err
		}},
		{what: "GetRevisionFromLeader", want: fmt.Sprintf("read key %s of KV bucket %s at revision 1 from its stream's leader: %s", key, kv.Bucket(), named), run: func() error {
			_, err := kv.GetRevisionFromLeader(ended, key, 1)
			return err
		}},
	}
	bare := func(t *testing.T, when string) {
		t.Helper()
		for _, row := range rows {
			if err := row.run(); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrReconnecting) {
				t.Fatalf("control: %s under a ctx that had ended answered %v %s, want ctx's own error, which names no reconnect", row.what, err, when)
			}
		}
		ctx := testwait.Context(t)
		if _, err := kv.GetFromLeader(ctx, key); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("control: GetFromLeader of a key never written %s answered %v, want nats.ErrKeyNotFound", when, err)
		}
	}
	bare(t, "before the hold")

	hold.HoldReconnect(t, conn)
	answerByName(t, hold, conn, rows)

	releaseUntilConnected(t, hold, conn)
	bare(t, "once the hold was released")
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each answer has a wall-clock bound, heldBound and heldMargin.
func TestARequestWaitingForItsReplyAnswersAtItsEndWhenAHandshakeIsHeldUnderIt(t *testing.T) {
	const forwardWindow = 4 * time.Second
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	silent := testnats.Connect(t, testnats.URL(t))
	subject := fmt.Sprintf("held-handshake.silent.%d", time.Now().UnixNano())
	arrived := make(chan struct{}, 3)
	if _, err := silent.Subscribe(subject, func(*nats.Msg) { arrived <- struct{}{} }); err != nil {
		t.Fatalf("subscribe the silent subscriber: %v", err)
	}
	if err := silent.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the silent subscriber: %v", err)
	}
	before := conn.NumSubscriptions()

	type answer struct {
		what string
		err  error
		at   time.Time
	}
	answers := make(chan answer, 3)
	waiting := make(chan struct{}, 2)
	replyWait := func() { waiting <- struct{}{} }
	client.replyWaitBegins.Store(&replyWait)
	t.Cleanup(func() { client.replyWaitBegins.Store(nil) })
	ctx := testwait.Context(t)
	go func() {
		_, err := client.RequestCore(ctx, subject, conn.NewInbox(), nats.Header{"Envoy-Probe": []string{"held-handshake"}})
		answers <- answer{what: "RequestCore", err: err, at: time.Now()}
	}()
	go func() {
		_, err := client.requestConfirmed(ctx, subject, []byte("{}"))
		answers <- answer{what: "requestConfirmed", err: err, at: time.Now()}
	}()
	forward, err := client.StartRequestStoredTo(subject, contracts.Envelope{EventID: "evt-held-handshake-forward", Topic: subject}, "held-handshake-forward", forwardWindow, Keep{})
	if err != nil {
		t.Fatalf("control: the forward's send answered %v, want it sent", err)
	}
	go func() {
		_, err := forward.Wait()
		answers <- answer{what: "PendingForward.Wait", err: err, at: time.Now()}
	}()
	beforeAnAnswer := func(what string, fact <-chan struct{}) {
		t.Helper()
		select {
		case <-fact:
		case got := <-answers:
			t.Fatalf("control: %s answered while the row waited for %s: %v", got.what, what, got.err)
		case <-testwait.Context(t).Done():
			t.Fatalf("control: gave up waiting for %s at the test's deadline", what)
		}
	}
	for range 3 {
		beforeAnAnswer("a request to reach the silent subscriber", arrived)
	}
	for range 2 {
		beforeAnAnswer("a request to begin its wait for the reply", waiting)
	}
	select {
	case got := <-answers:
		t.Fatalf("control: %s answered %v before the hold, so it was not waiting for its reply when the connection dropped", got.what, got.err)
	default:
	}

	reports := watchStatus(t, conn)
	hold.HoldReconnect(t, conn)
	attempt := hold.Attempts()
	dropped := testwait.Receive(t, "nats.go's report of the drop", reports.lost).at
	ends := map[string]time.Time{"RequestCore": dropped, "requestConfirmed": dropped, "PendingForward.Wait": dropped}
	guard := time.NewTimer(heldBound + heldMargin)
	defer guard.Stop()
	got := map[string]answer{}
	for range 3 {
		select {
		case a := <-answers:
			got[a.what] = a
		case <-guard.C:
			t.Fatalf("only %d of 3 requests answered within 1 s of their ends while nats.go's lock was held: the others waited for the lock", len(got))
		}
	}
	if after := hold.Attempts(); after != attempt {
		t.Fatalf("the requests answered only after %d more handshake attempt(s) had reached the hold: they waited out the attempt held when they ended", after-attempt)
	}
	testnats.RequireLockHeld(t, conn)
	for what, end := range ends {
		if late := got[what].at.Sub(end); late > heldBound+heldMargin {
			t.Errorf("%s answered %s after its end, want within %s", what, late, heldBound+heldMargin)
		}
	}
	for _, what := range []string{"RequestCore", "requestConfirmed", "PendingForward.Wait"} {
		if err := got[what].err; !errors.Is(err, ErrRequestLostWithConnection) {
			t.Errorf("%s answered %v at the drop, want ErrRequestLostWithConnection", what, err)
		}
	}

	releaseUntilConnected(t, hold, conn)
	untilSubscriptions(t, conn, before, "every reply inbox the requests left to unsubscribe to be gone once the hold was released")
}

type doneWatch struct {
	context.Context
	once  sync.Once
	asked chan struct{}
}

func (d *doneWatch) Done() <-chan struct{} {
	d.once.Do(func() { close(d.asked) })
	return d.Context.Done()
}

//nolint:paralleltest // it changes readFloor, which every readWithin in the process reads.
func TestAPublishWhoseContextEndsInItsLockWaitPublishesNothing(t *testing.T) {
	const raisedFloor = 3 * time.Second
	floor := readFloor.Swap(int64(raisedFloor))
	t.Cleanup(func() { readFloor.Store(floor) })
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	subject := fmt.Sprintf("held-handshake.publish.%d", time.Now().UnixNano())
	var published atomic.Int64
	publish := func(msg *nats.Msg) error {
		published.Add(1)
		return conn.PublishMsg(msg)
	}
	confirmed := func(t *testing.T, when string) {
		t.Helper()
		ctx := testnats.Context(t)
		was := published.Load()
		if err := client.publishConfirmed(ctx, conn, &nats.Msg{Subject: subject, Data: []byte("{}")}, publish); err != nil || published.Load() != was+1 {
			t.Fatalf("control: a publish with a live ctx %s answered %v and published %d time(s), want nil and once", when, err, published.Load()-was)
		}
		published.Store(0)
	}
	confirmed(t, "before the hold")

	hold.HoldReconnect(t, conn)
	live, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	watched := &doneWatch{Context: live, asked: make(chan struct{})}
	answered := make(chan error, 1)
	go func() {
		answered <- client.publishConfirmed(watched, conn, &nats.Msg{Subject: subject, Data: []byte("{}")}, publish)
	}()
	select {
	case <-watched.asked:
	case err := <-answered:
		t.Fatalf("control: the publish answered %v before it read the connection's state", err)
	case <-testwait.Context(t).Done():
		t.Fatal("control: the publish had not reached its read of the connection's state by the test's deadline")
	}
	cancel()
	hold.Release()
	want := fmt.Sprintf("bus: window elapsed before the publish to %q was flushed: context canceled", subject)
	err := testwait.Receive(t, "the answer of the publish whose ctx ended in its lock wait, once the hold was released", answered)
	if errors.Is(err, ErrReconnecting) {
		t.Fatalf("control: the publish answered %v: its read did not answer within %s of its start, so the row did not reach its case", err, raisedFloor)
	}
	if err == nil || err.Error() != want || !errors.Is(err, context.Canceled) {
		t.Errorf("the publish whose ctx ended in its lock wait answered %v, want %q", err, want)
	}
	if n := published.Load(); n != 0 {
		t.Fatalf("the publish whose ctx ended in its lock wait was called %d time(s), want none", n)
	}

	untilReconnected(t, conn)
	confirmed(t, "once the hold was released")
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each answer has a wall-clock bound, heldBound and heldMargin.
func TestAWindowRequestAnswersAtItsDeadlineWhenAHandshakeIsHeldBeforeItsSend(t *testing.T) {
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	silent := testnats.Connect(t, testnats.URL(t))
	subject := fmt.Sprintf("held-handshake.window.%d", time.Now().UnixNano())
	arrived := make(chan *nats.Msg, 4)
	if _, err := silent.ChanSubscribe(subject, arrived); err != nil {
		t.Fatalf("subscribe the silent subscriber: %v", err)
	}
	if err := silent.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the silent subscriber: %v", err)
	}
	item := contracts.Envelope{EventID: "evt-held-handshake-window", Topic: subject}
	w := client.WindowUntil(nil).(*window)
	before := conn.NumSubscriptions()
	control, err := w.request(subject, item, RequestOptions{MsgID: "held-handshake-window-control", Timeout: heldBound})
	if err != nil {
		t.Fatalf("control: a request before the hold was refused before it was sent: %v", err)
	}
	testwait.Receive(t, "control: a request before the hold to reach the subscriber", arrived)
	if err := control(); !errors.Is(err, ErrNotAcknowledged) {
		t.Fatalf("control: a request before the hold answered %v, want ErrNotAcknowledged", err)
	}
	inboxesGone := func(when string) {
		t.Helper()
		untilSubscriptions(t, conn, before, "the requests' inboxes to be gone "+when)
	}
	inboxesGone("before the hold")

	var (
		attempt  int64
		deadline time.Time
	)
	holdHere := func() {
		hold.HoldReconnect(t, conn)
		attempt = hold.Attempts()
	}
	deadlineSet := func(at time.Time) { deadline = at }
	w.requestSubscribed.Store(&holdHere)
	w.requestDeadlineSet.Store(&deadlineSet)
	wait, err := w.request(subject, item, RequestOptions{MsgID: "held-handshake-window", Timeout: heldBound})
	answered := time.Now()
	w.requestSubscribed.Store(nil)
	w.requestDeadlineSet.Store(nil)
	if wait != nil {
		t.Fatal("the request was sent although its read of the connection's state met a held handshake")
	}
	if deadline.IsZero() {
		t.Fatal("the request answered before it set its deadline: its read of the connection's state never began")
	}
	if late := answered.Sub(deadline); late > heldMargin {
		t.Fatalf("the request answered %s after its deadline, want within %s: its read waited for nats.go's lock", late, heldMargin)
	}
	if answered.Before(deadline) {
		t.Errorf("the request answered %s before its deadline", deadline.Sub(answered))
	}
	if after := hold.Attempts(); after != attempt {
		t.Fatalf("the request answered only after %d more handshake attempt(s) had reached the hold: it waited out the attempt held when it read", after-attempt)
	}
	testnats.RequireLockHeld(t, conn)
	if !errors.Is(err, ErrUnsent) || !errors.Is(err, ErrReconnecting) || !errors.Is(err, ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the request whose read met a held handshake answered %v, want ErrUnsent wrapping ErrReconnecting, ErrUnavailable and context.DeadlineExceeded", err)
	}

	releaseUntilConnected(t, hold, conn)
	inboxesGone("once the hold was released")
	select {
	case msg := <-arrived:
		t.Fatalf("the request whose read met a held handshake reached the subscriber: %s", msg.Data)
	case <-time.After(500 * time.Millisecond):
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each answer has a wall-clock bound, heldBound and heldMargin.
func TestAWindowRequestAnsweredOnceItsLinkChangedEndsItsInboxOffItsGoroutine(t *testing.T) {
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	subject := contracts.LegacyAgentSubject(fmt.Sprintf("ses_held_handshake_window_answer_%d", time.Now().UnixNano()))
	item := contracts.Envelope{EventID: "evt-held-handshake-window-answer", Topic: subject}
	w := client.WindowUntil(nil).(*window)
	before := conn.NumSubscriptions()

	var (
		attempt int64
		held    time.Time
	)
	holdOnAnswer := func(replies <-chan *nats.Msg) {
		testwait.Until(t, "control: the stream's acknowledgement to reach the request's inbox (the last read is how many replies the inbox held)",
			func() (int, bool) { return len(replies), len(replies) > 0 })
		hold.HoldReconnect(t, conn)
		attempt = hold.Attempts()
		held = time.Now()
	}
	w.requestWaitBegins.Store(&holdOnAnswer)
	t.Cleanup(func() { w.requestWaitBegins.Store(nil) })
	timeout := 24 * time.Hour
	if end, bounded := testwait.GiveUpAt(t); bounded {
		timeout = time.Until(end)
	}
	wait, err := w.request(subject, item, RequestOptions{MsgID: ForwardMsgID("held-handshake-window-answer", subject), Timeout: timeout})
	if err != nil {
		t.Fatalf("control: the request was refused before it was sent: %v", err)
	}
	answer := wait()
	took := time.Since(held)
	if took > heldBound+heldMargin {
		t.Fatalf("the request answered %s after the handshake was held, want within %s: its inbox's end waited for nats.go's lock", took, heldBound+heldMargin)
	}
	if after := hold.Attempts(); after != attempt {
		t.Fatalf("the request answered only after %d more handshake attempt(s) had reached the hold: it waited out the attempt held when its wait began", after-attempt)
	}
	testnats.RequireLockHeld(t, conn)
	if answer != nil {
		t.Errorf("the request whose acknowledgement was in its inbox answered %v, want nil", answer)
	}

	releaseUntilConnected(t, hold, conn)
	untilSubscriptions(t, conn, before, "the request's inbox to be gone once the hold was released")
}
