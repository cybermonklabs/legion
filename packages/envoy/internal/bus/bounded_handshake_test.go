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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// heldBound is the bound a row's caller gives its call while a handshake is held.
	heldBound = 300 * time.Millisecond
	// waitEnded is the error of a wait for the connection that ctx ended (reconnectWaitEnded).
	waitEnded = "bus: NATS is reconnecting: context deadline exceeded"
)

// heldRow is one call a row makes while a handshake is held: what names it, run makes it and
// returns its error, and want is the text that error must read.
type heldRow struct {
	what string
	run  func() error
	want string
}

// atBound is a row that makes call under a ctx bounded at heldBound. An answer that comes while
// that ctx is still live, read from ctx itself right after call returned, is an error that says
// so: a call made during a handshake waits for the connection within its bound, as a call made
// between two attempts does, so it answers only once its ctx has ended.
func atBound(what, want string, call func(context.Context) error) heldRow {
	return heldRow{what: what, want: want, run: func() error {
		ctx, cancel := context.WithTimeout(context.Background(), heldBound)
		defer cancel()
		err := call(ctx)
		if ctx.Err() == nil {
			return fmt.Errorf("%w, with its ctx still live, before its bound of %s: it did not wait for the connection within its bound", err, heldBound)
		}
		return err
	}}
}

// answerByName runs rows at once while hold holds conn's handshake, and fails the test unless every
// row answers within the handshake attempt held when the rows began
// (HandshakeHold.AnswersWithinAttempt). Its callers hold the handshake with
// HoldReconnectUntilEnded, under which that attempt ends only when the row releases the hold, so a
// row that waits for nats.go's connection lock gives no answer while the hold holds, and the wait
// for its answer gives up, naming it. Each answer must be ErrReconnecting, carry ctx's
// context.DeadlineExceeded, and read its row's want.
func answerByName(t *testing.T, hold *testnats.HandshakeHold, conn *nats.Conn, rows []heldRow) {
	t.Helper()
	calls := make([]func() error, len(rows))
	for i, row := range rows {
		calls[i] = row.run
	}
	answers := hold.AnswersWithinAttempt(t, conn, "a call during the held handshake", calls...)
	for i, err := range answers {
		if !errors.Is(err, ErrReconnecting) || !errors.Is(err, context.DeadlineExceeded) || err.Error() != rows[i].want {
			t.Errorf("%s answered %v during the held handshake, want %q", rows[i].what, err, rows[i].want)
		}
	}
}

// answerByNameAfterReadGraces starts each row while fake stands still, then waits for one read
// grace per row at the same deadline before moving fake. The cloned rows leave the original calls
// available for controls after the hold is released.
func answerByNameAfterReadGraces(t *testing.T, hold *testnats.HandshakeHold, conn *nats.Conn, fake *clocktest.Fake, rows []heldRow) {
	t.Helper()
	graceEnd := fake.Now().Add(ConnLockWait)
	heldRows := slices.Clone(rows)
	for i, row := range rows {
		called := runCall(func() (struct{}, error) { return struct{}{}, row.run() })
		heldRows[i].run = func() error {
			<-called.done
			return called.err
		}
	}
	fake.AwaitArmedCountAt(t, "each call's read grace during the held handshake", graceEnd, len(rows))
	fake.Set(graceEnd)
	answerByName(t, hold, conn, heldRows)
}

// releaseUntilConnected releases hold and waits until nats.go has reconnected conn
// (untilConnected).
func releaseUntilConnected(t *testing.T, hold *testnats.HandshakeHold, conn *nats.Conn) {
	t.Helper()
	hold.Release()
	untilConnected(t, conn)
}

// untilConnected waits until nats.go reads conn as connected, through the shared wait
// (testwait.Until), whose one end is its give-up; its failure names the status it read last.
func untilConnected(t *testing.T, conn *nats.Conn) {
	t.Helper()
	testwait.Until(t, "the connection to reconnect once the hold was released", func() (nats.Status, bool) {
		status := conn.Status()
		return status, status == nats.CONNECTED
	})
}

// untilSubscriptions waits until conn holds want subscriptions, through the shared wait
// (testwait.Until), whose one end is its give-up; its failure names how many conn held at its last
// read. A row passes the count conn held before its requests, so the wait ends once every
// unsubscribe the requests left running has landed.
func untilSubscriptions(t *testing.T, conn *nats.Conn, want int, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		held := conn.NumSubscriptions()
		return held, held == want
	})
}

// awaitArmedWhileRunning waits until a timer due at end is armed on fake, as AwaitArmedAt does,
// and after each reading of the fake that finds no such timer reads whether call, which arms it,
// has returned (untilOrEnded): a timer found armed passes the wait even when call has returned
// since. A call that returned with no such timer armed arms nothing more, so the row fails at once
// and prints the call's answer, where a wait on the fake alone would run on until testwait gives up
// near the test binary's deadline, naming the timer and not the answer.
func awaitArmedWhileRunning[T any](t *testing.T, fake *clocktest.Fake, end time.Time, what string, call *running[T]) {
	t.Helper()
	if !untilOrEnded(t, what, call.ended, func() bool { return slices.ContainsFunc(fake.Armed(), end.Equal) }) {
		t.Fatalf("waiting for %s, the call that arms it returned first and answered %+v, %v (due at %v; the fake at %v holds %v)", what, call.value, call.err, end, fake.Now(), fake.Armed())
	}
}

// A bucket call that its caller bounds by ctx answers at that bound while nats.go holds its
// connection lock through a reconnect's handshake, and the call never starts. Bounded reads the
// connection's state before it starts the call, and each read waits for that lock. So Bounded
// makes each read on a goroutine of its own and waits for it within ctx (readWithin). A read made
// on the caller's goroutine would hold the caller until the handshake attempt ends, at the client's
// connect timeout (connectTimeout, 5 s), long past the caller's bound. The row holds the handshake
// under a connect timeout of the test's own (HoldReconnectUntilEnded), so the attempt ends only
// when the row releases the hold, and runs three calls at once while it is held, each with a call
// that counts its starts:
//   - Bounded under a ctx bounded at 300 ms, which answers once that bound has passed, and not
//     before: its ctx has ended when it returns (atBound);
//   - Bounded under a ctx that had ended before the call, which answers once ConnLockWait has
//     passed;
//   - endedUnsent, the read Bounded makes for a ctx it finds ended, under that same ctx.
//
// Each answers `bus: NATS is reconnecting: context deadline exceeded`, ErrReconnecting with ctx's
// error, within the handshake attempt held when the calls began (answerByName). No call starts,
// during the hold or after its release.
//
// The controls: a call bounded at 300 ms starts and answers before the hold, and again once the
// hold is released and the connection is back, so the answers are the hold's. The negative control
// makes Bounded's reads on the caller's goroutine: then no call answers while the attempt is held,
// which only the row's release ends, and the wait for their answers gives up, naming the first.
func TestABoundedCallAnswersAtItsBoundDuringAHeldHandshake(t *testing.T) {
	t.Parallel()
	fake := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	client, hold := heldHandshakeClient(t, WithClock(fake), WithReconnectWait(shortReconnectWait))
	conn := client.Connection()
	clk := clockOwning(conn)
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

	hold.HoldReconnectUntilEnded(t, conn)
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
	answerByNameAfterReadGraces(t, hold, conn, fake, []heldRow{
		atBound(fmt.Sprintf("Bounded under a ctx bounded at %s", heldBound), waitEnded, func(ctx context.Context) error {
			return unanswered(Bounded(ctx, conn, call))
		}),
		{what: "Bounded under a ctx that had ended", want: waitEnded, run: func() error {
			return unanswered(Bounded(ended, conn, call))
		}},
		{what: "endedUnsent under a ctx that had ended", want: waitEnded, run: func() error {
			return endedUnsent(ended, clk, conn)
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

// A client's wait for its connection answers at its caller's bound while nats.go holds its
// connection lock through a reconnect's handshake, and so does each read of the connection's state
// that a request or a core publish makes. Each read waits for that lock, so each is made on a
// goroutine of its own and waited for within ctx. A read made on the caller's goroutine would hold
// the caller until the handshake attempt ends, at the client's connect timeout (connectTimeout,
// 5 s), and a registration's session consumer requests would answer seconds past their budget.
// The row holds the handshake under a connect timeout of the test's own (HoldReconnectUntilEnded),
// so the attempt ends only when the row releases the hold, and runs four calls at once while it is
// held, each under a ctx bounded at 300 ms:
//   - ensureConnWithContext, the wait every send of the client makes first;
//   - LastStoredMessage, a public request through requestConfirmed, whose wait it is;
//   - publishConfirmed, a core publish, whose read of the connection's state before its send waits
//     for the lock, with a publish that counts its calls;
//   - SessionConsumers.streamState, whose wait for a stream read names ctx's end by the connection's
//     state (namedOn): the read it waits for is itself waiting for the connection.
//
// The first three answer `bus: NATS is reconnecting: context deadline exceeded` once their bound
// has passed, and not before: each one's ctx has ended when it returns (atBound); the stream
// read's wait answers `bus: NATS is reconnecting`, which carries ctx's error. Each answers within
// the handshake attempt held when the calls began (answerByName), and the publish is never called.
//
// The controls: before the hold and once it is released and the connection is back, the wait
// answers nil, the read of a subject the stream holds nothing on answers nats.ErrMsgNotFound, the
// publish is confirmed, and the stream read answers, each under a ctx that ends only at the shared
// wait's give-up (testnats.Context). The negative control makes the reads on the caller's
// goroutine: then no call answers while the attempt is held, which only the row's release ends, and
// the wait for their answers gives up, naming the first.
func TestAClientsWaitForItsConnectionAnswersAtItsBoundDuringAHeldHandshake(t *testing.T) {
	t.Parallel()
	fake := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	client, hold := heldHandshakeClient(t, WithClock(fake), WithReconnectWait(shortReconnectWait))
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

	hold.HoldReconnectUntilEnded(t, conn)
	answerByNameAfterReadGraces(t, hold, conn, fake, []heldRow{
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

// A read of the client's connection state holds no lock of the client's while it waits for
// nats.go's connection lock, so a bounded send made beside it during a reconnect's handshake
// answers at its bound. SubOK and a recovery's subscriptionsHealthy each read the connection's
// status, which waits for nats.go's lock, and neither holds the client's lock across that read.
// Client.Connected waits on neither lock: it reads the flag the connection's events keep
// (connected_test.go). Every send takes the client's lock to read its connection
// (ensureConnWithContext, Connection). A read that held the client's lock across the status read
// would make a /healthz read or a recovery during a handshake hold every bounded send until the
// attempt ends, at the client's connect timeout (connectTimeout, 5 s).
//
// The row holds one handshake under a connect timeout of the test's own (HoldReconnectUntilEnded),
// so the attempt ends only when the row releases the hold, and starts the two reads, each on a
// goroutine whose id it notes. It waits until each of those goroutines waits for nats.go's
// connection lock (waitsForConnLock), and then makes three bounded sends at once, each under a ctx
// bounded at 300 ms: ensureConnWithContext, Bounded on the connection Connection reads, and
// LastStoredMessage. Each answers `bus: NATS is reconnecting: context deadline exceeded` once its
// bound has passed, and not before: its ctx has ended when it returns (atBound); and each answers
// within the handshake attempt held when the sends began (answerByName). The Bounded call never
// starts.
//
// The controls: before the hold the client reads its connection as connected; the two reads are
// still waiting when the sends have answered, so the sends answered beside them; and each read
// answers once the hold is released. The negative control holds the client's lock across the
// status read of each of the two reads: then a read that waits for nats.go's lock holds the
// client's, and every send or read that needs the client's lock waits behind it until the row
// releases the hold. A read held there never comes to wait for nats.go's lock, so the wait for the
// two to do so gives up, its last reading naming the read that waits for a lock of the client's
// instead; were every read to reach nats.go's lock, the sends would wait for the client's, and the
// wait for their answers would give up, naming the first.
func TestAClientsStateReadsHoldNoLockOfItsOwnDuringAHeldHandshake(t *testing.T) {
	t.Parallel()
	fake := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	client, hold := heldHandshakeClient(t, WithClock(fake), WithReconnectWait(shortReconnectWait))
	conn := client.Connection()
	if !client.Connected() || !client.subscriptionsHealthy() {
		t.Fatal("control: before the hold the client reads its connection as not live")
	}

	hold.HoldReconnectUntilEnded(t, conn)
	reads := []struct {
		what string
		read func() bool
	}{
		{what: "SubOK", read: client.SubOK},
		{what: "subscriptionsHealthy", read: client.subscriptionsHealthy},
	}
	readAnswers := make(chan string, len(reads))
	type reader struct {
		what      string
		goroutine uint64
	}
	readers := make(chan reader, len(reads))
	for _, r := range reads {
		go func() {
			readers <- reader{what: r.what, goroutine: goroutinetest.ID()}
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
	var reading []reader
	for range reads {
		reading = append(reading, testwait.Receive(t, "control: a read of the client's connection state to start", readers))
	}
	testwait.Until(t, "the two reads to wait for nats.go's connection lock, which the held handshake holds (the reading is each read's state)", func() (string, bool) {
		stillWaiting("before the sends began")
		states := make([]string, len(reading))
		waiting := true
		traces := goroutinetest.Traces()
		for i, r := range reading {
			state, waits := waitsForConnLock(traces, r.goroutine)
			states[i] = r.what + ": " + state
			waiting = waiting && waits
		}
		return fmt.Sprintf("%q", states), waiting
	})
	testnats.RequireLockHeld(t, conn)

	var started atomic.Int64
	subject := KeptRoleSubject(fmt.Sprintf("held-handshake-reads-%d", time.Now().UnixNano()))
	answerByNameAfterReadGraces(t, hold, conn, fake, []heldRow{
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

// A legacy JetStream request whose nats.Context had ended names its error within that context
// during a reconnect's handshake. nats.go answers such a request with ctx's error at once, before
// it takes its connection lock, and the name of that error reads the connection's status (namedOn),
// which waits for that lock. namedOn makes that read within the request's context (readWithin). A
// read made at once on the caller's goroutine would answer the request only when the handshake
// attempt ends, at the client's connect timeout (connectTimeout, 5 s). A caller whose budget
// earlier steps spent makes such a request: the listener's /healthz read of its durable, a
// durable's bind wait, and the stream ensure under a run's context that the drop ended
// (requestsUnder). The row holds one handshake under a connect timeout of the test's own
// (HoldReconnectUntilEnded), so the attempt ends only when the row releases the hold, and makes
// four requests at once while it is held, each under a ctx that had ended before the call:
//   - StreamInfo through the client's JetStream context with nats.Context, the shape of those
//     callers;
//   - StreamInfo through requestsUnder over that context, which adds the nats.Context itself;
//   - KeyValue.GetFromLeader, the leader read of a key;
//   - KeyValue.GetRevisionFromLeader, the leader read of one revision of a key.
//
// Each answers `bus: NATS is reconnecting`, which carries ctx's error, once ConnLockWait has passed
// and within the handshake attempt held when the calls began (answerByName).
//
// The controls: the same four calls under the same ended ctx answer ctx's bare error, which names
// no reconnect, before the hold and once it is released and the connection is back; and the leader
// read under a ctx that ends only at the shared wait's give-up (testnats.Context) answers that the
// key is not there. The negative control makes the name's read at once on the caller's goroutine,
// whatever the request's context: then no call answers while the attempt is held, which only the
// row's release ends, and the wait for their answers gives up, naming the first.
//
// The bucket's open (EnsureKeyValue) arms its RequestTimeout, its read limits and its hang guard on
// the client's clock (WithClock), here a fake whose moment stands still (clocktest.New,
// movedAtTheGiveUp), which holds off timers on that clock until the row moves it. No bound ends the
// open however long the server takes, and the row waits for it to return through the
// shared wait (testwait.Returns), which names an open that does not.
// The open's requests wait to the test's give-up (heldHandshakeClient, answered), since each must
// be answered. The calls under the ended ctx and the leader read under testnats.Context carry a
// deadline of their own, so none arms RequestTimeout.
// During the hold, the row waits for all four read-grace timers to arm, then expires only that
// unchanged grace on the client's clock.
func TestARequestWhoseContextEndedIsNamedWithinItDuringAHeldHandshake(t *testing.T) {
	t.Parallel()
	const key = "never-written"
	fake := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	client, hold := heldHandshakeClient(t, WithClock(fake), WithReconnectWait(shortReconnectWait))
	conn := client.Connection()
	var kv KeyValue
	var err error
	testwait.Returns(t, "the bucket's open to return, while the row holds the client's clock", func() {
		kv, err = EnsureKeyValue(t.Context(), client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: "held-handshake-leader-read"})
	})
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
		if _, err := kv.GetFromLeader(testnats.Context(t), key); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("control: GetFromLeader of a key never written %s answered %v, want nats.ErrKeyNotFound", when, err)
		}
	}
	bare(t, "before the hold")

	hold.HoldReconnectUntilEnded(t, conn)
	answerByNameAfterReadGraces(t, hold, conn, fake, rows)

	releaseUntilConnected(t, hold, conn)
	bare(t, "once the hold was released")
}

// A request already waiting for its reply when nats.go begins a reconnect's handshake answers at
// its own bound. Its reply inbox ends with the wait, and an unsubscribe waits for nats.go's
// connection lock, which nats.go holds through the handshake. A wait that ends without a reply
// unsubscribes on a goroutine of its own (endReplies). An unsubscribe on the caller's goroutine
// would answer the request only when the handshake attempt ends, at the client's connect timeout
// (connectTimeout, 5 s): the listener's connection probe (RequestCore), a session consumer's
// request (requestConfirmed) and a role forward's wait for the stream (PendingForward.Wait) would
// each answer past its bound.
//
// The row sends the three requests to a subject a silent subscriber takes and never answers, so no
// reply and no no-responders answer comes. Once each has reached the subscriber, and the probe and
// the consumer request have each begun their wait for the reply (the client's replyWaitBegins seam:
// their publish and flush are confirmed then), it holds the reconnect's handshake under a connect
// timeout of the test's own (HoldReconnectUntilEnded), so the attempt ends only when the row
// releases the hold. Once Wait has armed its window's end on the fake (the row's wait for that arm
// reads the three answers too, so a request that answered first fails the row at once and prints
// it), the probe's and the consumer request's ctx is cancelled, and the forward's window, 4 s from
// its send on the client's clock (WithClock), a clocktest.Fake only the row moves before the test's
// give-up (movedAtTheGiveUp), ends during the hold: the row stands the fake just before it, where
// Wait is still waiting, and then moves the fake to it. Each answers within the attempt held when
// they ended (HandshakeHold.AnswersWithinAttempt): the probe with ctx's error, the consumer request
// with `bus: NATS is reconnecting`, which carries ctx's error, and the forward with
// ErrForwardNotStored. After cancellation, the row waits for the consumer request's ConnLockWait
// grace to arm before moving the fake. That move fires the grace and the window's end, but no
// other timer on that clock: the life check's period (lifeCheckEvery, 10 s) stays pending, and the
// requests, sent on a live connection, arm no recheck of it.
//
// The controls: no request answers before its end, so each was waiting for its reply when the hold
// began; each answers only after its end: the probe's and the consumer request's answers carry
// ctx's error, which the cancel gave, and the forward's Wait gives no answer while the fake stands
// just before its window's end and had seen the fake reach that end when it returned, read on its
// goroutine right after it returned; and once the hold is released, the connection holds as many
// subscriptions as before the requests, so every unsubscribe left running has landed. The negative
// control unsubscribes on the caller's goroutine: then no request answers while the attempt is
// held, which only the row's release ends, and the wait for their answers gives up, naming the
// first.
func TestARequestWaitingForItsReplyAnswersAtItsBoundWhenAHandshakeIsHeldUnderIt(t *testing.T) {
	t.Parallel()
	const forwardWindow = 4 * time.Second
	start := time.Now()
	fake := movedAtTheGiveUp(t, clocktest.New(start))
	client, hold := heldHandshakeClient(t, WithClock(fake), WithReconnectWait(shortReconnectWait))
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

	// forwardAnswer is the forward's answer, and whether its window had ended when Wait returned:
	// whether the client's fake stood at the window's deadline or past it, read on Wait's goroutine
	// right after it returned.
	type forwardAnswer struct {
		err        error
		windowOver bool
	}
	core, confirmed := make(chan error, 1), make(chan error, 1)
	forwarded := make(chan forwardAnswer, 1)
	waiting := make(chan struct{}, 2)
	replyWait := func() { waiting <- struct{}{} }
	client.replyWaitBegins.Store(&replyWait)
	t.Cleanup(func() { client.replyWaitBegins.Store(nil) })
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	go func() {
		_, err := client.RequestCore(ctx, subject, conn.NewInbox(), nats.Header{"Envoy-Probe": []string{"held-handshake"}})
		core <- err
	}()
	go func() {
		_, err := client.requestConfirmed(ctx, subject, []byte("{}"))
		confirmed <- err
	}()
	forward, err := client.StartRequestStoredTo(subject, contracts.Envelope{EventID: "evt-held-handshake-forward", Topic: subject}, "held-handshake-forward", forwardWindow, Keep{})
	if err != nil {
		t.Fatalf("control: the forward's send answered %v, want it sent", err)
	}
	go func() {
		_, err := forward.Wait()
		forwarded <- forwardAnswer{err: err, windowOver: !fake.Now().Before(forward.deadline)}
	}()
	// No request answers before its end, so each control wait below reads the three answers beside
	// its own channel: a request that answered makes neither fact, and a wait on its channel alone
	// would run on until testwait gives up near the test binary's deadline, naming the fact and not
	// the answer.
	beforeAnAnswer := func(what string, fact <-chan struct{}) {
		t.Helper()
		select {
		case <-fact:
		case err := <-core:
			t.Fatalf("control: RequestCore answered %v while the row waited for %s", err, what)
		case err := <-confirmed:
			t.Fatalf("control: requestConfirmed answered %v while the row waited for %s", err, what)
		case got := <-forwarded:
			t.Fatalf("control: PendingForward.Wait answered %v while the row waited for %s", got.err, what)
		case <-testwait.Context(t).Done():
			t.Fatalf("control: gave up waiting for %s at the test's deadline", what)
		}
	}
	for range 3 {
		beforeAnAnswer("a request to reach the silent subscriber", arrived)
	}
	// The forward's send returned once its flush was confirmed, so its wait is the reply's; the
	// probe and the consumer request say when theirs begins.
	for range 2 {
		beforeAnAnswer("a request to begin its wait for the reply", waiting)
	}
	notYet := func(when string) {
		t.Helper()
		select {
		case err := <-core:
			t.Fatalf("control: RequestCore answered %v %s, so it was not waiting for its reply when the hold began", err, when)
		case err := <-confirmed:
			t.Fatalf("control: requestConfirmed answered %v %s, so it was not waiting for its reply when the hold began", err, when)
		case got := <-forwarded:
			t.Fatalf("control: PendingForward.Wait answered %v %s, so it was not waiting for its reply when the hold began", got.err, when)
		default:
		}
	}
	notYet("before the hold")

	hold.HoldReconnectUntilEnded(t, conn)
	// Wait arms its window's end on the fake as it begins. The row waits for that arm, reading the
	// three answers before each reading of the fake (notYet): a request that answered before its end
	// fails the row at once, and a Wait that returned arms nothing, where a wait on the fake alone
	// would run on until testwait gives up, naming the arm and not the answer.
	windowEnds := start.Add(forwardWindow)
	testwait.Until(t, "PendingForward.Wait to arm its window's end on the fake (the last read is the deadlines armed there)", func() ([]time.Time, bool) {
		notYet("before its end, during the hold")
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, windowEnds.Equal)
	})
	// The probe's and the consumer request's end; the forward's is its window's, which Wait has
	// armed on the fake: Wait gives no answer while the fake stands just before it, and ends once
	// the fake reaches it.
	graceEnd := fake.Now().Add(ConnLockWait)
	cancel()
	fake.AwaitArmedAt(t, "the consumer request's read grace after its context ends during the held handshake", graceEnd)
	standJustBefore(t, fake, windowEnds, "the forward's window, which its Wait waits until")
	requireNothingYet(t, forwarded, "PendingForward.Wait's answer")
	fake.Set(windowEnds)
	var forwardGot forwardAnswer
	answers := hold.AnswersWithinAttempt(t, conn, "a request whose end came during the held handshake (RequestCore, requestConfirmed, PendingForward.Wait, in that order)",
		func() error { return <-core },
		func() error { return <-confirmed },
		func() error {
			forwardGot = <-forwarded
			return forwardGot.err
		})
	if err := answers[0]; !errors.Is(err, context.Canceled) {
		t.Errorf("RequestCore answered %v, want ctx's error", err)
	}
	if err := answers[1]; !errors.Is(err, ErrReconnecting) || !errors.Is(err, context.Canceled) {
		t.Errorf("requestConfirmed answered %v, want ErrReconnecting with ctx's error", err)
	}
	if err := answers[2]; !errors.Is(err, ErrForwardNotStored) {
		t.Errorf("PendingForward.Wait answered %v, want ErrForwardNotStored", err)
	}
	if !forwardGot.windowOver {
		t.Errorf("PendingForward.Wait answered %v before its window had ended", answers[2])
	}

	releaseUntilConnected(t, hold, conn)
	untilSubscriptions(t, conn, before, "every reply inbox the requests left to unsubscribe to be gone once the hold was released")
}

// A forward's window runs on its client's clock (WithClock): the window StartRequestStoredTo
// starts, which bounds its wait for a connection, and the deadline PendingForward.Wait waits until.
// Each subtest gives its client a clocktest.Fake that only the subtest moves before the test's
// give-up (movedAtTheGiveUp), and the window's end is armed on the fake, which the row waits for
// reading the call's end too, so a call that returned first fails the row at once and prints its
// answer (awaitArmedWhileRunning); the wait it ends is still pending, read off the fake
// (requireArmed) and off the call, which has not answered, while the fake stands just before that
// end, and it ends once the fake reaches it (endsOnlyAt):
//   - the wait for a connection: a forward started once the client's server has stopped waits for
//     the reconnect within its window, and answers ErrReconnecting with context.DeadlineExceeded,
//     the error of a wait for the connection that its window ended (reconnectWaitEnded);
//   - Wait: a forward sent to a subject a silent subscriber takes, so no reply and no no-responders
//     answer comes, waits for the stream's acknowledgement until the end of its window, and
//     answers ErrForwardNotStored.
//
// A client without the option, or with nil, runs these on the real clock:
// TestWithClockSetsTheClockOfAClientsTimers reads that such a client's clock is clock.Real. The
// two subtests run at once, each on a client of its own built through ConnectLettingRetries
// (ownRetryingClient and sharedRetryingClient): the wait for a connection on a server of its own,
// which it stops, and Wait on an account of its own on the package's shared server.
func TestAForwardsWindowRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	const window = 4 * time.Second
	item := contracts.Envelope{EventID: "evt-forward-window-clock", Topic: "forward-window.clock"}
	t.Run("the wait for a connection", func(t *testing.T) {
		t.Parallel()
		start := time.Now()
		fake := movedAtTheGiveUp(t, clocktest.New(start))
		client, server := ownRetryingClient(t, WithClock(fake))
		cutUntilDisconnected(t, client, server)
		ended := runCall(func() (*PendingForward, error) {
			return client.StartRequestStoredTo(item.Topic, item, "forward-window-clock-connection", window, Keep{})
		})
		awaitArmedWhileRunning(t, fake, start.Add(window), "the forward's window to be armed on the fake", ended)
		endsOnlyAt(t, fake, start.Add(window), "the forward's window", ended.done)
		if err := ended.err; !errors.Is(err, ErrReconnecting) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the forward started while its client reconnects ended with %v, want ErrReconnecting with its window's end", err)
		}
	})
	t.Run("Wait", func(t *testing.T) {
		t.Parallel()
		start := time.Now()
		fake := movedAtTheGiveUp(t, clocktest.New(start))
		client := sharedRetryingClient(t, WithClock(fake))
		silent := testnats.Connect(t, testnats.URL(t))
		if _, err := silent.Subscribe(item.Topic, func(*nats.Msg) {}); err != nil {
			t.Fatalf("subscribe the silent subscriber: %v", err)
		}
		if err := silent.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the silent subscriber: %v", err)
		}
		forward, err := client.StartRequestStoredTo(item.Topic, item, "forward-window-clock-wait", window, Keep{})
		if err != nil {
			t.Fatalf("control: the forward's send answered %v, want it sent", err)
		}
		ended := runCall(func() (StoredAck, error) { return forward.Wait() })
		awaitArmedWhileRunning(t, fake, start.Add(window), "the forward's window to be armed on the fake", ended)
		endsOnlyAt(t, fake, start.Add(window), "the forward's window", ended.done)
		if err := ended.err; !errors.Is(err, ErrForwardNotStored) {
			t.Fatalf("the forward nothing acknowledged ended its wait with %v, want ErrForwardNotStored", err)
		}
	})
}

// doneWatch is ctx, reporting the first call of its Done: a readWithin under it calls Done first,
// just before it starts its read.
type doneWatch struct {
	context.Context
	once  sync.Once
	asked chan struct{}
}

func (d *doneWatch) Done() <-chan struct{} {
	d.once.Do(func() { close(d.asked) })
	return d.Context.Done()
}

// A core publish whose ctx ends while its read of the connection's state waits for nats.go's lock
// publishes nothing, even when that read then answers: readWithin gives a read ConnLockWait however
// soon ctx ends, so its answer can come after ctx ended. So publishConfirmed reads ctx again once
// the read has answered. A publish that read ctx only before the read would send its subscribers a
// message its caller is told failed, and the caller's retry would deliver it twice.
//
// The row holds a reconnect's handshake under a connect timeout of the test's own
// (HoldReconnectUntilEnded), so the attempt ends only when the row releases the hold, and the read
// waits for nats.go's lock. It starts the publish under a ctx that reports the read's start
// (doneWatch), cancels ctx, then releases the hold, so nats.go completes the handshake and lets the
// lock go, and the read answers. The publish answers
// `bus: window elapsed before the publish to "<subject>" was flushed: context canceled`, and its
// publish is never called; its answer is waited for through the shared wait. The client has its
// own stationary clock (WithClock), which the row keeps unmoved until the handshake and state
// read finish. So the unchanged ConnLockWait grace cannot end the read before it answers.
//
// The controls: a publish with a live ctx before the hold and once the connection is back is
// confirmed and calls its publish once each; and the answer is not ErrReconnecting, so the read
// answered after ctx ended rather than leaving the publish unsent at the floor. The negative
// control has publishConfirmed read ctx only before the read: then it publishes.
func TestAPublishWhoseContextEndsInItsLockWaitPublishesNothing(t *testing.T) {
	t.Parallel()
	fake := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	client, hold := heldHandshakeClient(t, WithClock(fake), WithReconnectWait(shortReconnectWait), WithConnectTimeout(UntilGiveUp(t)))
	conn := client.Connection()
	subject := fmt.Sprintf("held-handshake.publish.%d", time.Now().UnixNano())
	var published atomic.Int64
	publish := func(msg *nats.Msg) error {
		published.Add(1)
		return conn.PublishMsg(msg)
	}
	confirmed := func(t *testing.T, when string) {
		t.Helper()
		was := published.Load()
		if err := client.publishConfirmed(testnats.Context(t), conn, &nats.Msg{Subject: subject, Data: []byte("{}")}, publish); err != nil || published.Load() != was+1 {
			t.Fatalf("control: a publish with a live ctx %s answered %v and published %d time(s), want nil and once", when, err, published.Load()-was)
		}
		published.Store(0)
	}
	confirmed(t, "before the hold")

	hold.HoldReconnectUntilEnded(t, conn)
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
	err := testwait.Receive(t, "the publish whose ctx ended in its lock wait to answer once the hold was released", answered)
	if errors.Is(err, ErrReconnecting) {
		t.Fatalf("control: the publish answered %v: its read did not answer while the row held its grace clock, so the row did not reach its case", err)
	}
	if err == nil || err.Error() != want || !errors.Is(err, context.Canceled) {
		t.Errorf("the publish whose ctx ended in its lock wait answered %v, want %q", err, want)
	}
	if n := published.Load(); n != 0 {
		t.Fatalf("the publish whose ctx ended in its lock wait was called %d time(s), want none", n)
	}

	untilConnected(t, conn)
	confirmed(t, "once the hold was released")
}

// A window's request whose read of the connection's state, before its send, meets a reconnect's
// handshake answers at its deadline and sends nothing. The read (observe) takes nats.go's
// connection lock, which nats.go holds through the handshake, so the request waits for the read
// only until its deadline (window.observeToSend). A read made on the caller's goroutine with no
// bound would answer the request only when the attempt ends, at the client's connect timeout
// (connectTimeout, 5 s), whatever its own timeout.
//
// The window's pin reads no state of nats.go's, and the inbox's subscribe before the read takes the
// lock too, so a handshake reaches the read only when it begins between the two. The row holds it
// there: the window's requestSubscribed seam stops the request once its inbox is subscribed (the
// row's wait for that stop reads the request's answer too, so a request that returned first fails
// the row at once and prints it), the row holds the reconnect's handshake under a connect timeout
// of the test's own (HoldReconnectUntilEnded), so the attempt ends only when the row releases the
// hold, and then lets the request, with a timeout of 300 ms, go on to read the connection's state.
// That timeout, the bound under test, is the request's own, and it runs on the client's
// acknowledgement clock (WithPublishAcknowledgementClock, window.requestTimeout): a fake that
// stands at the control's end, where nothing moves it but the row. The read arms its 300 ms there
// as it begins; the row waits for that arm (the wait reads the request's answer too, so a request
// that answered first fails the row at once and prints it), stands the fake just before its end,
// where the request has not answered yet, and only then moves the fake to it. The row then waits
// for ConnLockWait to arm on a second fake (WithClock) and moves that read-grace clock to its end.
// The request answers no sooner than its timeout, with no elapsed wall-clock verdict. It answers
// `bus: NATS is reconnecting`, ErrUnavailable with its timeout's error, within the attempt held
// when it read (HandshakeHold.AnswersWithinAttempt). The window's requestDeadlineSet seam reports
// the request's deadline when the request sets it, before the read, so a request that answered
// with no deadline set never began its read. Nothing reaches the subject's subscriber: once the
// hold is released, the inbox the request left is gone, and a marker the client then publishes on
// the same connection is the first message the subscriber gets, since NATS hands a subscriber one
// connection's messages in the order that connection sent them.
//
// The controls: before the hold, a request of the same window reaches the subscriber, and ends at
// its timeout and no sooner: its wait for an answer times out on a fake clock
// (WithPublishAcknowledgementClock), on which it arms its own 300 ms; it still waits while the
// row stands the fake just before that end, and answers ErrNotAcknowledged once the row moves the
// fake there (endsOnlyAt), and its inbox is gone then. The row's wait for that arm reads the
// request's answer too. The negative control calls observe on the caller's goroutine (with the
// seam kept): then the request gives no answer while the attempt is held, which only the row's
// release ends, and the wait for its answer gives up.
func TestAWindowRequestAnswersAtItsDeadlineWhenAHandshakeIsHeldBeforeItsSend(t *testing.T) {
	t.Parallel()
	acknowledgements := clocktest.New(time.Now())
	reads := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	client, hold := heldHandshakeClient(t, WithClock(reads), WithReconnectWait(shortReconnectWait),
		WithPublishAcknowledgementClock(acknowledgements),
		WithWindowClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))))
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
	due := acknowledgements.Now().Add(heldBound)
	control, err := w.request(subject, item, RequestOptions{MsgID: "held-handshake-window-control", Timeout: heldBound})
	if err != nil {
		t.Fatalf("control: a request before the hold was refused before it was sent: %v", err)
	}
	testwait.Receive(t, "control: a request before the hold to reach the subscriber", arrived)
	// Nothing acknowledges a request to a subject the stream does not capture, so it ends at its
	// timeout, on the acknowledgement clock, and its inbox goes.
	controlled := runCall(func() (struct{}, error) { return struct{}{}, control() })
	awaitArmedWhileRunning(t, acknowledgements, due, "control: the request before the hold to arm its timeout, its own 300 ms on the acknowledgement clock", controlled)
	endsOnlyAt(t, acknowledgements, due, "control: the timeout of the request before the hold", controlled.done)
	if err := controlled.err; !errors.Is(err, ErrNotAcknowledged) {
		t.Fatalf("control: a request before the hold answered %v, want ErrNotAcknowledged", err)
	}
	untilSubscriptions(t, conn, before, "the control request's inbox to be gone before the hold")

	subscribed := make(chan struct{})
	goOn := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(letGo)
	stop := func() {
		close(subscribed)
		<-goOn
	}
	var deadline time.Time
	deadlineSet := func(at time.Time) { deadline = at }
	w.requestSubscribed.Store(&stop)
	w.requestDeadlineSet.Store(&deadlineSet)
	requested := runCall(func() (func() error, error) {
		return w.request(subject, item, RequestOptions{MsgID: "held-handshake-window", Timeout: heldBound})
	})
	select {
	case <-subscribed:
	case <-requested.done:
		t.Fatalf("the request returned before its inbox was subscribed (requestSubscribed), and answered %v", requested.err)
	case <-testwait.Context(t).Done():
		t.Fatal("gave up waiting for the request's inbox to be subscribed (requestSubscribed) at the test's deadline")
	}
	w.requestSubscribed.Store(nil)
	hold.HoldReconnectUntilEnded(t, conn)
	// Nothing has moved the acknowledgement clock since the control's end, so the read arms its
	// timeout heldBound past where the clock stands as the request goes on.
	readDue := acknowledgements.Now().Add(heldBound)
	letGo()
	awaitArmedWhileRunning(t, acknowledgements, readDue, "the request whose read met the held handshake to arm its read's timeout, its own 300 ms on the acknowledgement clock", requested)
	standJustBefore(t, acknowledgements, readDue, "the timeout of the read of the request whose read met the held handshake")
	requireNothingYet(t, requested.done, "the answer of the request whose read met the held handshake")
	acknowledgements.Set(readDue)
	graceEnd := reads.Now().Add(ConnLockWait)
	awaitArmedWhileRunning(t, reads, graceEnd, "the held state read's grace after the acknowledgement deadline", requested)
	reads.Set(graceEnd)
	hold.AnswersWithinAttempt(t, conn, "the request whose read of the connection's state met the held handshake", func() error {
		<-requested.done
		return requested.err
	})
	w.requestDeadlineSet.Store(nil)
	if requested.value != nil {
		t.Fatal("the request was sent although its read of the connection's state met a held handshake")
	}
	if deadline.IsZero() {
		t.Fatal("the request answered before it set its deadline: its read of the connection's state never began")
	}
	if err := requested.err; !errors.Is(err, ErrReconnecting) || !errors.Is(err, ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) || err.Error() != "bus: "+ErrReconnecting.Error() {
		t.Errorf("the request whose read met a held handshake answered %v, want `bus: NATS is reconnecting` wrapping ErrUnavailable and its timeout's error", err)
	}

	releaseUntilConnected(t, hold, conn)
	untilSubscriptions(t, conn, before, "the inbox the request left to be gone once the hold was released")
	const marker = "marker"
	if err := conn.Publish(subject, []byte(marker)); err != nil {
		t.Fatalf("control: publish the marker once the connection was back: %v", err)
	}
	if msg := testwait.Receive(t, "the marker published once the connection was back to reach the subscriber", arrived); string(msg.Data) != marker {
		t.Fatalf("the request whose read met a held handshake reached the subscriber: %s", msg.Data)
	}
}

// A window's request whose answer is waiting in its inbox when nats.go begins a reconnect's
// handshake answers at once, and its inbox ends off its goroutine. The wait unsubscribes on its own
// goroutine only for a reply it took as the reply arrived, while the window's connection is still
// current (window.request, endReplies). A wait that took any answer it read for a reply over a
// live link, also one found waiting once the connection changed (drained), would unsubscribe on its
// own goroutine, which waits for nats.go's connection lock. The request would then answer only when
// the attempt ends, at the client's connect timeout (connectTimeout, 5 s).
//
// The row sends a request the stream acknowledges, on a subject the stream captures. The window's
// requestWaitBegins seam stops the request's wait as it begins (the row's wait for that stop reads
// the wait's answer too, so a wait that returned first fails the row at once and prints it); the
// row waits until the stream's acknowledgement is in the inbox, holds the reconnect's handshake
// under a connect timeout of the test's own (HoldReconnectUntilEnded), so the attempt ends only
// when the row releases the hold, waits for the life the window pinned to end (lifeEnded), and then
// lets the wait go on. connLife's drain ends that life on a goroutine of its own as it takes
// nats.go's report of the drop, and nothing orders that before the hold takes the attempt, so a
// wait let go before then would take its reply while the window's connection was still current
// and rightly end its inbox on its own goroutine, behind the held lock. The wait then finds the
// acknowledgement, whichever of its cases it takes first: the reply's or the connection's change.
// It answers nil within the attempt held then (HandshakeHold.AnswersWithinAttempt, which reads,
// once it has answered, that the lock is still held and that no later attempt has reached the
// hold), and the inbox is gone once the hold is released. The request's own timeout runs on an
// acknowledgement clock the row never moves (WithPublishAcknowledgementClock), so only the
// acknowledgement answers it.
//
// The controls: the acknowledgement is in the inbox before the hold begins. The negative control
// takes every answer the wait reads for a reply over a live link: then the request gives no answer
// while the attempt is held, which only the row's release ends, and the wait for its answer gives
// up. A life that does not end at nats.go's report fails the row at the wait for that end, which
// gives up: the client's life check cannot end it either, since its reads wait for the lock the
// held attempt holds.
func TestAWindowRequestAnsweredOnceItsLinkChangedEndsItsInboxOffItsGoroutine(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithReconnectWait(shortReconnectWait),
		WithPublishAcknowledgementClock(clocktest.Held()),
		WithWindowClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))))
	conn := client.Connection()
	subject := contracts.LegacyAgentSubject(fmt.Sprintf("ses_held_handshake_window_answer_%d", time.Now().UnixNano()))
	item := contracts.Envelope{EventID: "evt-held-handshake-window-answer", Topic: subject}
	w := client.WindowUntil(nil).(*window)
	before := conn.NumSubscriptions()

	began := make(chan (<-chan *nats.Msg), 1)
	goOn := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(letGo)
	stop := func(replies <-chan *nats.Msg) {
		began <- replies
		<-goOn
	}
	w.requestWaitBegins.Store(&stop)
	t.Cleanup(func() { w.requestWaitBegins.Store(nil) })
	wait, err := w.request(subject, item, RequestOptions{MsgID: ForwardMsgID("held-handshake-window-answer", subject), Timeout: time.Minute})
	if err != nil {
		t.Fatalf("control: the request was refused before it was sent: %v", err)
	}
	answered := make(chan error, 1)
	go func() { answered <- wait() }()
	var replies <-chan *nats.Msg
	select {
	case replies = <-began:
	case err := <-answered:
		t.Fatalf("control: the request's wait answered %v before its wait for its answer began (requestWaitBegins)", err)
	case <-testwait.Context(t).Done():
		t.Fatal("control: gave up waiting for the request's wait for its answer to begin (requestWaitBegins) at the test's deadline")
	}
	testwait.Until(t, "control: the stream's acknowledgement to reach the request's inbox (the reading is how many replies the inbox holds)", func() (int, bool) {
		held := len(replies)
		return held, held > 0
	})
	hold.HoldReconnectUntilEnded(t, conn)
	waitForLifeEnded(t, w.lifeEnded())
	answer := hold.AnswersWithinAttempt(t, conn, "the request whose acknowledgement was in its inbox", func() error {
		letGo()
		return <-answered
	})[0]
	if answer != nil {
		t.Errorf("the request whose acknowledgement was in its inbox answered %v, want nil", answer)
	}

	releaseUntilConnected(t, hold, conn)
	untilSubscriptions(t, conn, before, "the request's inbox to be gone once the hold was released")
}

// A forward whose stream answers it over a live link as a duplicate with no sequence
// (ErrDuplicateWithoutSequence) ends its inbox on Wait's own goroutine, as every reply taken over a
// live link does (endReplies). A return for that answer that set no replied would have Wait
// unsubscribe on a goroutine of its own and answer with its inbox still subscribed.
//
// The row forwards to a subject a responder answers with a duplicate that names no sequence, as
// nats-server v2.10.29 answered an id it had staged at 0. Once that answer is in the forward's
// inbox, the row holds nats.go's connection lock with a write (HoldWriteLock), on a connection that
// stays connected, and calls Wait on a goroutine whose id it notes. The unsubscribe waits for that
// lock, so Wait gives no answer while the write holds it: the row waits until Wait's goroutine
// waits for the lock (waitsForConnLock), where nothing but the lock's release ends its wait, and
// only then lets the lock go. Wait then answers ErrForwardNotStored wrapping
// ErrDuplicateWithoutSequence, and its inbox is gone.
//
// The controls: the lock is still held (RequireLockHeld), and the connection is still in the life
// the inbox was subscribed in, once Wait waits for it. The negative control returns for that
// answer with no replied: then Wait unsubscribes on a goroutine of its own and answers while the
// write holds the lock, with its inbox still subscribed, and its own goroutine never waits for the
// lock; the row lets the lock go only once it does, so that answer fails the row however slow the
// machine is to give it.
//
// The forward's window, a minute from its send, is armed on the client's clock (WithClock), a fake
// whose Now stands still and that nothing moves before the test's give-up (clocktest.New,
// movedAtTheGiveUp). The send sets the window's end, and Wait arms it on the fake only once the row
// has staged the responder's answer and the held lock. The fake's Now has not moved since the send,
// so the whole minute is still ahead then, however long the staging took. The fake holds timers
// on that clock, so the window never ends the send or Wait: only the responder's answer and the
// lock's release do, however long they take. The row waits for the send to return through the
// shared wait (testwait.Returns), which names a send that does not.
func TestAForwardAnsweredADuplicateWithNoSequenceEndsItsInboxOnItsGoroutine(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))))
	conn := client.Connection()
	responder := testnats.Connect(t, testnats.URL(t))
	subject := fmt.Sprintf("held-write.duplicate.%d", time.Now().UnixNano())
	if _, err := responder.Subscribe(subject, func(msg *nats.Msg) {
		_ = msg.Respond([]byte(`{"stream":"ENVOY_NOTIFICATIONS","seq":0,"duplicate":true}`))
	}); err != nil {
		t.Fatalf("subscribe the responder: %v", err)
	}
	if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the responder: %v", err)
	}
	item := contracts.Envelope{EventID: "evt-held-write-duplicate", Topic: subject}
	var forward *PendingForward
	var err error
	testwait.Returns(t, "the forward's send to return, on a client whose clock the row never moves", func() {
		forward, err = client.StartRequestStoredTo(subject, item, "held-write-duplicate", time.Minute, Keep{})
	})
	if err != nil {
		t.Fatalf("control: the forward's send answered %v, want it sent", err)
	}
	testwait.Until(t, "the responder's duplicate to reach the forward's inbox (the reading is how many replies it holds)", func() (int, bool) {
		pending, _, _ := forward.replies.Pending()
		return pending, pending > 0
	})

	thaw := hold.HoldWriteLock(t, conn)
	waiter := make(chan uint64, 1)
	answers := make(chan error, 1)
	go func() {
		waiter <- goroutinetest.ID()
		_, err := forward.Wait()
		answers <- err
	}()
	waiting := testwait.Receive(t, "control: Wait's goroutine to start", waiter)
	testwait.Until(t, "Wait to wait for nats.go's connection lock, which the write holds, to end its inbox on its own goroutine (the reading is its goroutine's state)", func() (string, bool) {
		select {
		case err := <-answers:
			subscribed := forward.replies.IsValid()
			thaw()
			t.Fatalf("Wait answered %v while a write held nats.go's lock (its inbox still subscribed: %t), want it to end its inbox first, on its own goroutine", err, subscribed)
		default:
		}
		return waitsForConnLock(goroutinetest.Traces(), waiting)
	})
	testnats.RequireLockHeld(t, conn)
	if !lifeCurrent(forward.life) {
		t.Fatal("control: the connection left the life the forward's inbox was subscribed in while the write held the lock")
	}
	thaw()
	err = testwait.Receive(t, "Wait's answer once the write let nats.go's lock go", answers)
	if !errors.Is(err, ErrForwardNotStored) || !errors.Is(err, ErrDuplicateWithoutSequence) {
		t.Errorf("the forward answered a duplicate with no sequence returned %v, want ErrForwardNotStored wrapping ErrDuplicateWithoutSequence", err)
	}
	if forward.replies.IsValid() {
		t.Error("the forward's inbox was still subscribed when Wait answered, want it ended on Wait's goroutine")
	}
}
