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

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	heldBound = 300 * time.Millisecond
	waitEnded = "bus: NATS is reconnecting: context deadline exceeded"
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
	answers := hold.AnswersWithinAttempt(t, conn, "a call during the held handshake", calls...)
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

// If this test fails because it is brittle, delete it.
func TestABoundedCallAnswersAtItsBoundDuringAHeldHandshake(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	runs := func(t *testing.T, when string) {
		t.Helper()
		ctx := testnats.Context(t)
		ran, answered, err := Bounded(ctx, conn, func() (bool, error) { return true, nil })
		if !ran || !answered || err != nil {
			t.Fatalf("control: a call %s ran (%t) and was answered (%t) with %v, want it run and answered nil", when, ran, answered, err)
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
func TestAClientsWaitForItsConnectionAnswersAtItsBoundDuringAHeldHandshake(t *testing.T) {
	t.Parallel()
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

	hold.HoldReconnectUntilEnded(t, conn)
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

// If this test fails because it is brittle, delete it.
func TestAClientsStateReadsHoldNoLockOfItsOwnDuringAHeldHandshake(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, answered(t)...)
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
func TestARequestWhoseContextEndedIsNamedWithinItDuringAHeldHandshake(t *testing.T) {
	t.Parallel()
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

	hold.HoldReconnectUntilEnded(t, conn)
	answerByName(t, hold, conn, rows)

	releaseUntilConnected(t, hold, conn)
	bare(t, "once the hold was released")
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
	floor := readFloor.Swap(int64(testwait.UntilGiveUp(t)))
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
	err := testwait.Receive(t, "the answer of the publish whose ctx ended in its lock wait, once the hold was released", answered)
	if errors.Is(err, ErrReconnecting) {
		t.Fatalf("control: the publish answered %v: its read did not answer before the raised floor (readFloor) ended, so the row did not reach its case", err)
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
