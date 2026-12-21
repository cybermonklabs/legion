package bus

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lostRequestWait is the deadline the rows below give the request whose connection is cut: the
// listener's sessionConsumerCallTimeout, the wait a relay restart's calls hold.
const lostRequestWait = 5 * time.Second

// lostRequestAfterReconnect bounds from above how long after the reconnect a request lost with its
// connection may take to fail: it fails at the drop, before the reconnect, and the bound leaves the
// client's connection event and one check of the connection, with room for a loaded test machine,
// and is far inside lostRequestWait.
const lostRequestAfterReconnect = 500 * time.Millisecond

// awaitBeforeTheAnswer waits until read reports fact, which call's request must reach before call
// can answer, and fails the row where call answers first. Such an answer makes fact impossible, so
// a wait that could not see it would run to the test binary's give-up and fail every row after it
// in the binary. A session consumers' client (withLossAtOnce), or a call under WithLockHeld, gives
// that answer with nothing wrong in the call: it answers ErrRequestLostWithConnection with nothing
// sent when its read of the connection's status does not answer within ConnLockWait and the
// status record cannot vouch for the connection, after a status report nats.go may have dropped
// or before the client has followed the connection (request_lost.go's connForRequest and
// upWithinLockWait). A loaded machine alone does not make it: a client started in the foreground
// follows its connection before its constructor returns (install), and the record then answers
// for that connection until nats.go reports a change. On any other client, and on such a
// connection with nothing reported before the call, an early answer is a defect, which the wait
// names the same way. answered must be buffered: the wait reads that an answer is queued
// (len) without taking it, so the row still reads an answer that came after fact. Where an answer
// is queued and fact is not seen, read is asked once more, since fact may have come just before
// the answer; the failure is made here, after the wait, so it names the caller's line.
func awaitBeforeTheAnswer[V, A any](t *testing.T, fact, call string, answered <-chan A, read func() (V, bool)) {
	t.Helper()
	early := false
	testwait.Until(t, fact, func() (V, bool) {
		value, holds := read()
		if !holds && len(answered) > 0 {
			value, holds = read()
			early = !holds
		}
		return value, holds || early
	})
	if early {
		t.Fatalf("%s answered %v before %s", call, <-answered, fact)
	}
}

// awaitRelaySent waits until relay has counted want sends of its subject since it was armed, and
// fails where call answers first (awaitBeforeTheAnswer).
func awaitRelaySent[A any](t *testing.T, relay *testnats.UnansweredRelay, want int, call string, answered <-chan A) {
	t.Helper()
	awaitBeforeTheAnswer(t, fmt.Sprintf("the relay to count %d sends of %s", want, relay.Subject()), call, answered, func() (int, bool) {
		sent := relay.Sent()
		return sent, sent >= want
	})
}

// awaitFlushedSinceDrop waits until the server's answer to the first PING after the request relay
// dropped is in the client's socket (testnats.UnansweredRelay.FlushedSinceDrop). A client without
// WithSilentCutDetection keeps nats.go's two-minute PingInterval, past any row, so that PING is
// the flush's, and a cut made after it finds the publish confirmed and the call waiting on its
// reply rather than on its flush, which nats.go would fail at the cut on its own.
func awaitFlushedSinceDrop(t *testing.T, relay *testnats.UnansweredRelay) {
	t.Helper()
	testwait.Until(t, "the server to answer the flush behind the dropped "+relay.Subject(), func() (bool, bool) {
		flushed := relay.FlushedSinceDrop()
		return flushed, flushed
	})
}

// lostAnswer is what a call whose request a row lost answered, and when.
type lostAnswer struct {
	err error
	at  time.Time
}

// awaitRelayedReconnect waits, until the test's deadline, for the reconnect
// testnats.UnansweredRelay.DropAndWatchReconnect watches, and returns its moment.
func awaitRelayedReconnect(t *testing.T, reconnected <-chan time.Time) time.Time {
	t.Helper()
	return testwait.Receive(t, "the connection to reconnect through the relay", reconnected)
}

// String prints the error alone. A wait prints an answer that came too early with %v
// (awaitBeforeTheAnswer), and %v of a lostAnswer would print its error's address, since fmt calls
// no Error method through an unexported field.
func (a lostAnswer) String() string { return fmt.Sprint(a.err) }

// cutAndAwaitReconnect cuts every link of relay once its dropped request is out, and returns when
// conn has reconnected through it.
func cutAndAwaitReconnect(t *testing.T, relay *testnats.UnansweredRelay, conn *nats.Conn) time.Time {
	t.Helper()
	return awaitRelayedReconnect(t, relay.DropAndWatchReconnect(t, conn))
}

// requireLostAtTheReconnect requires the call that began at began, within bound, to have answered
// ErrRequestLostWithConnection no later than lostRequestAfterReconnect after the reconnect, and
// sooner than bound less lostRequestAfterReconnect after it began. An answer at the drop meets
// both; one at the bound misses the second however late the reconnect came.
func requireLostAtTheReconnect(t *testing.T, what string, answers <-chan lostAnswer, began time.Time, bound time.Duration, reconnected time.Time) {
	t.Helper()
	answer := testwait.Receive(t, what+", whose connection was cut, to answer", answers)
	took, after := answer.at.Sub(began), answer.at.Sub(reconnected)
	if !errors.Is(answer.err, ErrRequestLostWithConnection) || after > lostRequestAfterReconnect || took >= bound-lostRequestAfterReconnect {
		t.Fatalf("%s whose connection was cut under it answered %v, %s after it began and %s after the reconnect; want %v within %s of the reconnect and sooner than %s after it began, not at its %s bound",
			what, answer.err, took.Round(time.Millisecond), after.Round(time.Millisecond), ErrRequestLostWithConnection, lostRequestAfterReconnect, bound-lostRequestAfterReconnect, bound)
	}
}

// loseWithTheConnection arms relay to drop the next send of its subject, makes call, which what
// names, within bound on conn's client, and cuts relay's links once that send is out: the order of
// a request whose bytes reached the socket and then died with it. It returns when call began, where
// the moment conn reconnects comes (testnats.UnansweredRelay.DropAndWatchReconnect), and where
// call's answer comes.
func loseWithTheConnection(t *testing.T, relay *testnats.UnansweredRelay, conn *nats.Conn, bound time.Duration, what string, call func(context.Context) error) (began time.Time, reconnected <-chan time.Time, answers <-chan lostAnswer) {
	t.Helper()
	relay.Arm(1)
	began = time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	t.Cleanup(cancel)
	answered := make(chan lostAnswer, 1)
	go func() {
		err := call(ctx)
		answered <- lostAnswer{err: err, at: time.Now()}
	}()
	awaitRelaySent(t, relay, 1, what, answered)
	return began, relay.DropAndWatchReconnect(t, conn), answered
}

// requireLostWithTheConnection makes call within lostRequestWait on conn's client, loses its
// request with the connection (loseWithTheConnection), and requires call to answer
// ErrRequestLostWithConnection no later than lostRequestAfterReconnect after the reconnect and
// before its bound (requireLostAtTheReconnect). It suits a call whose request waits on nats.go's
// response subscription with no flush behind it - a KV read or write, a JetStream publish - which
// nats.go fails at no cut, so the one thing that can end it early is the connection watch, which
// ends it at the drop.
func requireLostWithTheConnection(t *testing.T, relay *testnats.UnansweredRelay, conn *nats.Conn, what string, call func(context.Context) error) {
	t.Helper()
	began, reconnected, answers := loseWithTheConnection(t, relay, conn, lostRequestWait, what, call)
	requireLostAtTheReconnect(t, what, answers, began, lostRequestWait, awaitRelayedReconnect(t, reconnected))
}

// lostReadBound is the bound the reads requireLostBeforeHalfItsBound loses are held to: well above
// the reconnect the row cuts its connection into (nats.go dials the same server again after its
// ReconnectWait, 1 s), so a read that fails before half of it failed at the drop, or at the latest
// at the reconnect, and not at its bound. roles.Buckets holds its reads to 2 s (readTimeout), which
// leaves no such margin over that second; the takeover records are read within their caller's
// context, the claim route's handover window of 10 minutes among them.
const lostReadBound = 8 * time.Second

// requireLostBeforeHalfItsBound makes call within bound on conn's client, loses its request with
// the connection (loseWithTheConnection), and requires call to answer ErrRequestLostWithConnection
// before half of bound from its start: a call that waited for its bound answers no sooner than the
// bound, so one that answers before half of it failed at the drop, or at the latest at the
// reconnect.
//
// How long the reconnect took does not decide the verdict, and is read only to name a failure:
// when the call missed half its bound and the reconnect came past a quarter of it, the row says it
// cannot tell a call that failed at a slow reconnect from one that failed at its bound. The row
// once required the reconnect within a quarter of bound before it read the answer, and failed a run
// whose call had answered the loss at the drop because nats.go's redial, a second's wait and then a
// dial and a handshake on a loaded runner, came 2.5 s after the call began.
func requireLostBeforeHalfItsBound(t *testing.T, relay *testnats.UnansweredRelay, conn *nats.Conn, what string, bound time.Duration, call func(context.Context) error) {
	t.Helper()
	began, reconnected, answers := loseWithTheConnection(t, relay, conn, bound, what, call)
	answer := testwait.Receive(t, what+", whose connection was cut, to answer", answers)
	took := answer.at.Sub(began)
	if errors.Is(answer.err, ErrRequestLostWithConnection) && took < bound/2 {
		// The rows' second read needs the connection back.
		awaitRelayedReconnect(t, reconnected)
		return
	}
	select {
	case at := <-reconnected:
		if reconnect := at.Sub(began); reconnect > bound/4 {
			t.Fatalf("%s whose connection was cut under it answered %v, %s after it began, and the connection reconnected %s after it began, past a quarter of its %s bound: the row cannot tell a call that failed at the reconnect from one that failed at its bound",
				what, answer.err, took.Round(time.Millisecond), reconnect.Round(time.Millisecond), bound)
		}
		t.Fatalf("%s whose connection was cut under it answered %v, %s after it began and %s after the reconnect; want %v before half its %s bound",
			what, answer.err, took.Round(time.Millisecond), answer.at.Sub(at).Round(time.Millisecond), ErrRequestLostWithConnection, bound)
	default:
		t.Fatalf("%s whose connection was cut under it answered %v, %s after it began, before the connection reconnected; want %v before half its %s bound",
			what, answer.err, took.Round(time.Millisecond), ErrRequestLostWithConnection, bound)
	}
}

// A consumer call whose request went out, and whose connection is then cut before the answer
// comes, fails with ErrRequestLostWithConnection at the drop rather than waiting out its
// deadline, and so no later than lostRequestAfterReconnect after the reconnect that follows. The
// relay drops the call's request but passes the flush behind it, so the publish is confirmed and
// the call is waiting on its reply when the link is cut: the order a relay restart met on a pod
// whose link died, where nats.go wakes no sync subscription and the call waited the restart's
// whole 5 s.
func TestAConsumerCallLostWithItsConnectionFailsAtTheDrop(t *testing.T) {
	// Not parallel: the call must fail within 500 ms of the reconnect it times.
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	const session = "ses_call_lost_with_connection"
	name, ok := SessionConsumerName(session)
	if !ok {
		t.Fatalf("no consumer name for %s", session)
	}
	relay := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("INFO", name))
	consumers, err := ConnectSessionConsumers([]string{relay.URL()}, 0, nil)
	if err != nil {
		t.Fatalf("connect session consumers through the relay: %v", err)
	}
	t.Cleanup(consumers.Close)
	conn := consumers.client.Connection()

	relay.Arm(1)
	began := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), lostRequestWait)
	defer cancel()
	answers := make(chan lostAnswer, 1)
	go func() {
		_, err := consumers.Info(ctx, session)
		answers <- lostAnswer{err: err, at: time.Now()}
	}()
	awaitRelaySent(t, relay, 1, "a consumer info", answers)
	awaitFlushedSinceDrop(t, relay)
	reconnected := cutAndAwaitReconnect(t, relay, conn)

	requireLostAtTheReconnect(t, "a consumer info", answers, began, lostRequestWait, reconnected)
}

// lostRelayedJetStream is a client's connection through relay, on the wall clock, and the
// JetStream context a start is given on it, opened with the MaxWait the listener and Dispatch open
// theirs with (RequestTimeout). A row of this file times a request lost with its connection against
// that wait, which its controls answer at, so neither the client nor the context runs on a test's
// clock (relayedJetStream's rows do).
func lostRelayedJetStream(t *testing.T, relay *testnats.UnansweredRelay) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	client, err := Connect([]string{relay.URL()})
	if err != nil {
		t.Fatalf("connect the client whose connection the read goes out on: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(nats.MaxWait(RequestTimeout))
	if err != nil {
		t.Fatalf("open JetStream through the relay: %v", err)
	}
	return client.Conn, js
}

// A KV read waited for through BoundedOn, the read a relay restart makes of the session's interest
// row (store.Registry.RefreshAt), fails with ErrRequestLostWithConnection at the drop when its
// connection is cut under it, and so no later than lostRequestAfterReconnect after the reconnect.
// nats.go sends the read on its shared response subscription and fails it only at its own MaxWait
// (10 s), and only ForceReconnect or a close clears that subscription's waiting requests, so a
// read sent into a socket that then died waited out its caller's whole deadline.
func TestAKeyValueReadLostWithItsConnectionFailsAtTheDrop(t *testing.T) {
	// Not parallel: the read must fail within 500 ms of the reconnect it times.
	const (
		bucket = "envoy_read_lost_with_connection"
		key    = "ses_read_lost"
	)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+"."+key)
	conn, js := lostRelayedJetStream(t, relay)
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	if _, err := kv.Put(key, []byte("row")); err != nil {
		t.Fatalf("write the key the row reads: %v", err)
	}

	requireLostWithTheConnection(t, relay, conn, "a KV read", func(ctx context.Context) error {
		_, _, err := BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(key) })
		return err
	})

	// The read made again on the connection that came back is answered.
	entry, answered, err := BoundedOn(context.Background(), kv, func() (nats.KeyValueEntry, error) { return kv.Get(key) })
	if err != nil || !answered || string(entry.Value()) != "row" {
		t.Fatalf("the read again after the reconnect = %v, answered %t; want the row", err, answered)
	}
}

// heldReconnectLine is a log handler that discards every record but the client's
// `envoy nats reconnected` line, whose Handle closes entered, once, and then waits until release is
// closed: a write that waits on its sink, as one to a file under write-back or to a full pipe can.
type heldReconnectLine struct {
	entered chan struct{}
	enter   sync.Once
	release chan struct{}
}

func (h *heldReconnectLine) Enabled(context.Context, slog.Level) bool { return true }

func (h *heldReconnectLine) Handle(_ context.Context, record slog.Record) error {
	if record.Message != "envoy nats reconnected" {
		return nil
	}
	h.enter.Do(func() { close(h.entered) })
	<-h.release
	return nil
}

func (h *heldReconnectLine) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *heldReconnectLine) WithGroup(string) slog.Handler { return h }

// A KV read waited for through BoundedOn, lost with its connection, fails with
// ErrRequestLostWithConnection at the drop, and so no later than lostRequestAfterReconnect after
// the reconnect, while the client's `envoy nats reconnected` line is held in its logger's handler
// (heldReconnectLine). nats.go runs the reconnect's callback on the connection's one callback
// goroutine, so a line written there would hold every callback behind it for as long as the write
// waited on its sink. The client hands the line to its connection's writer (callbackLines), which
// writes it on a goroutine of its own.
func TestALostRequestFailsAtTheDropWhileTheReconnectLineIsHeld(t *testing.T) {
	// Not parallel: the read must fail within 500 ms of the reconnect it times.
	const (
		bucket = "envoy_read_lost_under_held_line"
		key    = "ses_read_lost_under_held_line"
	)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+"."+key)
	h := &heldReconnectLine{entered: make(chan struct{}), release: make(chan struct{})}
	client, err := Connect([]string{relay.URL()}, WithLogger(slog.New(h)))
	if err != nil {
		t.Fatalf("connect the client whose connection the read goes out on: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(nats.MaxWait(RequestTimeout))
	if err != nil {
		t.Fatalf("open JetStream through the relay: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	// Cleanups run last-registered first, so the held line is let go before the bucket's delete
	// and the client's Close: the connection's writer writes the close's line after the held one,
	// so a line held through the Close would keep the writer's goroutine alive past the row.
	t.Cleanup(func() { close(h.release) })
	kv, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	if _, err := kv.Put(key, []byte("row")); err != nil {
		t.Fatalf("write the key the row reads: %v", err)
	}

	requireLostWithTheConnection(t, relay, client.Connection(), "a KV read whose reconnect line is held", func(ctx context.Context) error {
		_, _, err := BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(key) })
		return err
	})

	// The client wrote its reconnect line through this handler, which holds it until the row's
	// cleanup, so the read failed while the line was not yet written.
	testwait.Receive(t, "the client to write its envoy nats reconnected line after the read's failure", h.entered)
}

// A read through BoundedOn waits for no other client's connection. The listener's self-health
// probe sends its role lane's subscription again whenever it finds the lane inactive, as it does
// while the lane's connection reconnects (cmd/listener's checkRoleLane), and that send
// (Client.ResendRefusedCore) reads the lane's connection status under the client's own lock and
// through nats.go's connection lock, which nats.go holds through a reconnect's dial and handshake.
// Client.CoreSubOK, which /healthz asks of the lane, and the recovery's subscriptionsHealthy read
// that status with the client's lock released (connOpen), so neither waits under it. Two things
// keep a read off the role lane's held handshake, and either one is enough: BoundedOn takes its
// connection watch on a goroutine of its own beside the call (boundedBeside), and finding the
// client that owns a read's connection (clientOwning) takes no client's lock and reads each live
// client's copy of its connection. A lookup that took each live client's lock in turn, with the
// watch taken before the call started, would keep the read waiting out the role lane's held
// handshake, up to its connect timeout (5 s), past its own bound: the role lane reads a claim
// within 2 s (cmd/listener's roleHolderReadTimeout). Here another client's reconnect handshake is
// held (testnats.HandshakeHold) and its ResendRefusedCore holds that client's lock meanwhile, and
// the read must answer within that handshake attempt. It reads through a handle on a connection no
// client owns, for which the lookup reads every live client's copy, the held client's among them.
func TestAReadThroughBoundedOnWaitsForNoOtherClientsHeldHandshake(t *testing.T) {
	// Not parallel: its read must answer within the held handshake's attempt, a wall-clock bound.
	const (
		bucket = "envoy_read_beside_held_handshake"
		key    = "ses_read_beside"
	)
	conn := testnats.Connect(t, testnats.URL(t))
	js, err := conn.JetStream(nats.MaxWait(RequestTimeout))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	if _, err := kv.Put(key, []byte("row")); err != nil {
		t.Fatalf("write the key the row reads: %v", err)
	}

	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	lane, err := Connect([]string{hold.URL()})
	if err != nil {
		t.Fatalf("connect the other client through the handshake hold: %v", err)
	}
	t.Cleanup(lane.Close)
	t.Cleanup(hold.Release)
	laneConn := lane.Connection()
	hold.HoldReconnect(t, laneConn)
	// The self-health probe's send, made while the lane reconnects, holds the lane's lock until the
	// held attempt ends; resent closes once it returns.
	resent := make(chan struct{})
	go func() {
		_ = lane.ResendRefusedCore()
		close(resent)
	}()
	// The other client's lock is held by its ResendRefusedCore once every look finds it taken for
	// heldFor: every other hold of it lasts microseconds, which looks heldFor apart do not see.
	const heldFor = 50 * time.Millisecond
	var takenSince time.Time
	testwait.Until(t, fmt.Sprintf("the other client's ResendRefusedCore to hold its lock during its held handshake (taken at every look for %s)", heldFor), func() (time.Duration, bool) {
		select {
		case <-resent:
			t.Fatal("the other client's ResendRefusedCore returned during its held handshake: it did not hold its lock")
		default:
		}
		if lane.mu.TryLock() {
			lane.mu.Unlock()
			takenSince = time.Time{}
			return 0, false
		}
		if takenSince.IsZero() {
			takenSince = time.Now()
		}
		held := time.Since(takenSince)
		return held, held >= heldFor
	})

	answers := hold.AnswersWithinAttempt(t, laneConn, "a read through BoundedOn beside another client's held handshake", func() error {
		entry, answered, err := BoundedOn(t.Context(), kv, func() (nats.KeyValueEntry, error) { return kv.Get(key) })
		if err == nil && (!answered || string(entry.Value()) != "row") {
			return errors.New("the read answered no row")
		}
		return err
	})
	if answers[0] != nil {
		t.Fatalf("a read through BoundedOn beside another client's held handshake: %v", answers[0])
	}
}

// A role read waited for through BoundedOnConnection, the wait roles.Buckets holds each of its
// reads to (within), fails with ErrRequestLostWithConnection at the drop when its connection is cut
// under it once its watch is taken, rather than waiting out its bound: Dispatch's outbox makes two
// such reads to resolve a role's holder, and a hub link that drops under one cost the resolution
// that read's whole bound. The read is the one Buckets makes - a direct get of the role's claim on
// a handle opened on the client's connection - held to lostReadBound; the relay drops its request,
// and the cut comes once that request is out, by when the watch, which starts beside the call, has
// taken the connection's life and its reconnect count. The read fails before half the bound
// (requireLostBeforeHalfItsBound).
func TestARoleReadLostWithItsConnectionFailsAtTheDropNotAtItsBound(t *testing.T) {
	// Not parallel: it cuts a connection of its own through a relay, and a loaded process slows the
	// redial the verdict's failure message reads.
	const role = "reviewer"
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.DIRECT.GET.KV_"+RoleClaimBucket+".$KV."+RoleClaimBucket+"."+role)
	client, err := Connect([]string{relay.URL()})
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	CreateCopiedBucketsOn(client.Connection())
	js := client.JS()
	t.Cleanup(func() { _ = js.DeleteKeyValue(RoleClaimBucket) })
	if _, err := EnsureKeyValue(t.Context(), client.Connection(), js, &nats.KeyValueConfig{Bucket: RoleClaimBucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the role bucket: %v", err)
	}
	kv, err := OpenKeyValue(t.Context(), client.Connection(), js, RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket on the client's connection: %v", err)
	}
	if _, err := kv.Put(role, []byte(`{"holder_session_id":"ses_role_read_lost"}`)); err != nil {
		t.Fatalf("write the claim the row reads: %v", err)
	}
	read := func(ctx context.Context) (nats.KeyValueEntry, bool, error) {
		return BoundedOnConnection(ctx, client, func() (nats.KeyValueEntry, error) { return kv.Get(role) })
	}

	requireLostBeforeHalfItsBound(t, relay, client.Connection(), "a role read", lostReadBound, func(ctx context.Context) error {
		_, _, err := read(ctx)
		return err
	})

	// The read made again on the connection that came back is answered.
	ctx := testwait.Context(t)
	if entry, answered, err := read(ctx); err != nil || !answered || entry.Revision() == 0 {
		t.Fatalf("the role read again after the reconnect = %v, answered %t; want the claim", err, answered)
	}
}

// A leader read waited for through BoundedOn fails with ErrRequestLostWithConnection at the drop
// when its connection is cut under it, rather than waiting out its bound. The
// listener's leader reads run so, among them: the delete of a
// session's entry and its conditional delete (session.SessionRegistry.Delete and DeleteIf), the
// delete of a session's interest row (store's deleteInterest), each read of a session's record
// through session.SessionRegistry.RefreshFromLeader (before its consumer is deleted, in the
// interest and role claim reapers' test of a session the cache does not hold, in a soft claim's
// reads of the holder it would take the role from, in the claim route's read of its claimant,
// and in the registration view of GET /v1/registry/<id>, whose caller decides a delete on the
// client instance id it reads), the read of a role's claim that the session relay judges a role
// message by and the kept lane's handover resolves the role's holder with
// (store.Registry.RoleClaimFromLeader), and the read of a controller role's claim that decides
// whether a session's consumer filter keeps the role's notice lane (store's roleClaimFromLeader,
// under store.Registry.ReadLaneHolders).
// cistore's three reads of a CI record (Store.casState, Store.ClaimStillHeld and Store.storedAt)
// are also bound to their connection through their bus.KeyValue handle: casState and ClaimStillHeld
// pass context.Background, so RequestTimeout bounds each (GetFromLeader), and storedAt holds its
// read to recordWait (GetRevisionFromLeader), but all answer a lost reply at the drop. A leader read
// is a stream message get, `$JS.API.STREAM.MSG.GET.KV_<bucket>` (NewestFromLeader), whose answer
// nats.go waits for on its shared response subscription. The bus ends that wait at the loss even
// though nats.go leaves a bare request waiting out its bound. The read is
// GetFromLeader of a role's claim on a handle opened on the client's connection, held to
// lostReadBound; the relay drops its request, and the cut comes once that request is out. The read
// fails before half the bound (requireLostBeforeHalfItsBound).
func TestALeaderReadLostWithItsConnectionFailsAtTheDropNotAtItsBound(t *testing.T) {
	// Not parallel: it cuts a connection of its own through a relay, and a loaded process slows the
	// redial the verdict's failure message reads.
	const (
		role  = "reviewer"
		claim = `{"holder_session_id":"ses_leader_read_lost"}`
	)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.MSG.GET.KV_"+RoleClaimBucket)
	client, err := Connect([]string{relay.URL()})
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	CreateCopiedBucketsOn(client.Connection())
	js := client.JS()
	t.Cleanup(func() { _ = js.DeleteKeyValue(RoleClaimBucket) })
	if _, err := EnsureKeyValue(t.Context(), client.Connection(), js, &nats.KeyValueConfig{Bucket: RoleClaimBucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the role bucket: %v", err)
	}
	kv, err := OpenKeyValue(t.Context(), client.Connection(), js, RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket on the client's connection: %v", err)
	}
	if _, err := kv.Put(role, []byte(claim)); err != nil {
		t.Fatalf("write the claim the row reads: %v", err)
	}
	read := func(ctx context.Context) (nats.KeyValueEntry, bool, error) {
		return BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.GetFromLeader(ctx, role) })
	}

	requireLostBeforeHalfItsBound(t, relay, client.Connection(), "a leader read", lostReadBound, func(ctx context.Context) error {
		_, _, err := read(ctx)
		return err
	})

	// The read made again on the connection that came back is answered.
	ctx := testwait.Context(t)
	if entry, answered, err := read(ctx); err != nil || !answered || string(entry.Value()) != claim {
		t.Fatalf("the leader read again after the reconnect = %v, answered %t; want the claim", err, answered)
	}
}

// streamInfoThroughRelay connects the stream's owner to the test server directly, so the stream
// exists, and a client through a relay that drops the stream's STREAM.INFO once armed. The client
// owns no stream, so no ensure sends a STREAM.INFO of its own at the reconnect, and it reads the
// deployed subjects at its connect alone, before the row arms the relay.
func streamInfoThroughRelay(t *testing.T) (*testnats.UnansweredRelay, *Client) {
	t.Helper()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	client, err := Connect([]string{relay.URL()}, WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	return relay, client
}

// A read of the takeover records (Client.TakeoverRecords) fails with ErrRequestLostWithConnection
// at the drop when its connection is cut under its STREAM.INFO, rather than waiting out its bound:
// the claim route's handover makes that read under the role's guard and within its 10-minute
// window (cmd/listener's runTakenRoleDrain), and nats.go fails no request its connection drops, so
// without the connection watch a read whose answer died with the old socket would hold the guard
// for that whole window. The relay drops the STREAM.INFO, and the cut comes once it is out. The read
// fails before half its bound (requireLostBeforeHalfItsBound).
func TestATakeoverRecordsReadLostWithItsConnectionFailsAtTheDropNotAtItsBound(t *testing.T) {
	// Not parallel: it cuts a connection of its own through a relay, and a loaded process slows the
	// redial the verdict's failure message reads.
	relay, client := streamInfoThroughRelay(t)
	requireLostBeforeHalfItsBound(t, relay, client.Connection(), "a read of the takeover records", lostReadBound, func(ctx context.Context) error {
		_, err := client.TakeoverRecords(ctx, "")
		return err
	})

	// The read made again on the connection that came back is answered.
	ctx := testwait.Context(t)
	if _, err := client.TakeoverRecords(ctx, ""); err != nil {
		t.Fatalf("the read of the takeover records again after the reconnect = %v, want an answer", err)
	}
}

// A read of a role's keep-time lanes (Client.KeptRoleForLaneSubjects) fails with
// ErrRequestLostWithConnection at the reconnect when its connection is cut under its STREAM.INFO,
// as the read of the takeover records above does. Without the connection bound, a read whose
// answer died with the old socket would hold the role's guard for roleKeepDrainWindow without
// walking any keep-time lane. The read fails before half its bound (requireLostBeforeHalfItsBound).
func TestAKeepTimeLanesReadLostWithItsConnectionFailsAtTheReconnectNotAtItsBound(t *testing.T) {
	// Not parallel: it cuts a connection of its own through a relay, and a loaded process slows the
	// redial the verdict's failure message reads.
	relay, client := streamInfoThroughRelay(t)
	role := fmt.Sprintf("lost-keep-time-lanes-%d", time.Now().UnixNano())
	requireLostBeforeHalfItsBound(t, relay, client.Connection(), "a read of a role's keep-time lanes", lostReadBound, func(ctx context.Context) error {
		_, err := client.KeptRoleForLaneSubjects(ctx, role)
		return err
	})

	// The read made again on the connection that came back is answered.
	ctx := testwait.Context(t)
	if _, err := client.KeptRoleForLaneSubjects(ctx, role); err != nil {
		t.Fatalf("the read of the keep-time lanes again after the reconnect = %v, want an answer", err)
	}
}

// A read of a kept lane fails with ErrRequestLostWithConnection at the drop when its connection is
// cut before the answer comes, rather than waiting out its bound: the read goes through
// requestConfirmed, which waits for the reply under a watch of the connection it went out on, since
// nats.go fails no request whose connection drops. The lost read is the listener's head read
// (LastStoredMessage); the read made again after the reconnect is the kept-role sweep's walk
// (NextStoredMessage, cmd/listener's walkKeptCopies). The relay drops the read's STREAM.MSG.GET,
// and the cut comes only once the read is in its connection-watched wait (replyWaitBegins), which
// it enters after its publish's flush has answered: a cut before that answer fails the flush
// itself, the case TestAStoredReadNamesAnInterruptedFlush covers.
func TestAKeptCopyReadLostWithItsConnectionFailsAtTheDropNotAtItsBound(t *testing.T) {
	// Not parallel: the read must fail within 500 ms of the reconnect it times.
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	subject := KeptRoleSubject(fmt.Sprintf("lost-kept-copy-read-%d", time.Now().UnixNano()))
	stored, err := owner.JS().Publish(subject, []byte(`{"copy":1}`))
	if err != nil {
		t.Fatalf("store a kept copy on %s: %v", subject, err)
	}
	relay := testnats.StartUnansweredRelayOn(t, uri, storedMessageAPI)
	client, err := Connect([]string{relay.URL()}, WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	waiting := make(chan struct{}, 1)
	replyWait := func() {
		if relay.Sent() == 1 {
			select {
			case waiting <- struct{}{}:
			default:
			}
		}
	}
	client.replyWaitBegins.Store(&replyWait)
	t.Cleanup(func() { client.replyWaitBegins.Store(nil) })

	relay.Arm(1)
	began := time.Now()
	readCtx, cancelRead := context.WithTimeout(context.Background(), lostRequestWait)
	defer cancelRead()
	answers := make(chan lostAnswer, 1)
	go func() {
		_, err := client.LastStoredMessage(readCtx, subject)
		answers <- lostAnswer{err: err, at: time.Now()}
	}()
	awaitBeforeTheAnswer(t, "the read to enter its connection-watched wait for the reply",
		"a read of a kept lane", answers, func() (bool, bool) {
			select {
			case <-waiting:
				return true, true
			default:
				return false, false
			}
		})
	reconnected := cutAndAwaitReconnect(t, relay, conn)

	requireLostAtTheReconnect(t, "a read of a kept lane", answers, began, lostRequestWait, reconnected)
	if sent := relay.Sent(); sent != 1 {
		t.Fatalf("the lost read sent %d requests, want one: a request that may have reached the server is not sent again", sent)
	}

	// The read made again on the connection that came back is answered with the copy.
	ctx := testwait.Context(t)
	read, err := client.NextStoredMessage(ctx, subject, stored.Sequence)
	if err != nil {
		t.Fatalf("the read of the kept copy again after the reconnect = %v, want an answer", err)
	}
	if read.Sequence != stored.Sequence {
		t.Fatalf("the read of the kept copy again after the reconnect answered sequence %d, want %d, the copy stored on %s", read.Sequence, stored.Sequence, subject)
	}
}

// reconnectAfterTheAnswer is a link a row cuts through a proxy that refuses every dial while it is
// cut, so no reconnect can come before the row's call has answered, and restores once the call has
// answered (answered): a call that answers only once its connection is back waits out its own
// deadline with the link still cut. The reconnect's hooks (hook, the client's reconnect hook) run
// after the client reported the reconnect's event (queueReconnect), and cut returns when they
// have.
type reconnectAfterTheAnswer struct {
	proxy       *testnats.Proxy
	armed       atomic.Bool
	restore     sync.Once
	heard       sync.Once
	reconnected chan struct{}
	// at is when the reconnect's hooks ran, written before reconnected is closed.
	at time.Time
}

func newReconnectAfterTheAnswer(t *testing.T, uri string) *reconnectAfterTheAnswer {
	t.Helper()
	return &reconnectAfterTheAnswer{proxy: testnats.StartProxy(t, uri), reconnected: make(chan struct{})}
}

// answered restores the link the row cut, once: the row's call has answered.
func (r *reconnectAfterTheAnswer) answered() {
	if r.armed.Load() {
		r.restore.Do(r.proxy.Restore)
	}
}

func (r *reconnectAfterTheAnswer) hook(context.Context, *nats.Conn) error {
	if r.armed.Load() {
		r.heard.Do(func() {
			r.at = time.Now()
			close(r.reconnected)
		})
	}
	return nil
}

// cut cuts the link and returns when the reconnect's hooks have run: the link comes back only once
// the row's call has answered (answered).
func (r *reconnectAfterTheAnswer) cut(t *testing.T) time.Time {
	t.Helper()
	r.armed.Store(true)
	r.proxy.Cut()
	testwait.Receive(t, "the link to come back and the reconnect's hooks to run, which needs the call to answer while the link is cut", r.reconnected)
	return r.at
}

// A request whose watch reads the disconnect fails with ErrRequestLostWithConnection at the drop,
// while the link still refuses every reconnect, and so no later than lostRequestAfterReconnect
// after the reconnect that follows once it has answered (reconnectAfterTheAnswer): a disconnect
// alone ends a request (connWatch.lostRequest). The request goes to a subscriber that never
// answers.
//
// The control is a watch that reads a disconnect as none of the request's loss and ends it only at
// the reconnect that follows: the cut link brings no reconnect until the request has answered, so
// the request waits out its whole deadline.
func TestARequestWhoseWatchReadTheDisconnectFailsAtTheDrop(t *testing.T) {
	// Not parallel: the request must fail within 500 ms of the reconnect it times.
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	const subject = "request-lost.unanswered"
	silent := testnats.Connect(t, uri)
	asked := make(chan struct{}, 1)
	if _, err := silent.Subscribe(subject, func(*nats.Msg) {
		select {
		case asked <- struct{}{}:
		default:
		}
	}); err != nil {
		t.Fatalf("subscribe the subscriber that never answers: %v", err)
	}
	if err := silent.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscriber that never answers: %v", err)
	}
	link := newReconnectAfterTheAnswer(t, uri)
	client, err := Connect([]string{link.proxy.URL()}, WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	client.AddReconnectHook(link.hook)
	conn := client.Connection()

	began := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), lostRequestWait)
	defer cancel()
	answers := make(chan lostAnswer, 1)
	go func() {
		_, err := RequestOnConnection(ctx, client, func(ctx context.Context) (*nats.Msg, error) {
			return conn.RequestWithContext(ctx, subject, nil)
		})
		answers <- lostAnswer{err: err, at: time.Now()}
		link.answered()
	}()
	awaitBeforeTheAnswer(t, "the request to reach the subscriber that never answers",
		"a request to a subscriber that never answers", answers, func() (bool, bool) {
			select {
			case <-asked:
				return true, true
			default:
				return false, false
			}
		})
	reconnected := link.cut(t)

	requireLostAtTheReconnect(t, "a request to a subscriber that never answers", answers, began, lostRequestWait, reconnected)
}

// A pull whose watch reads the disconnect ends with ErrSessionPullReconnected at the drop, while
// the link still refuses every reconnect, rather than at the silence of twice its heartbeat, and so
// no later than lostRequestAfterReconnect after the reconnect that follows once it has answered
// (reconnectAfterTheAnswer), and sooner than its deadline less that span after it began: that
// reconnect comes only after the answer, so the span after it alone fails no late answer. A
// disconnect alone ends a pull (connWatch.lost), as it ends a request (connWatch.bound).
//
// The control is a watch that reads a disconnect as none of the pull's loss and ends it only at the
// reconnect that follows: the cut link brings no reconnect until the pull has answered, so the pull
// waits out its whole deadline.
func TestAPullWhoseWatchReadTheDisconnectEndsAtTheDrop(t *testing.T) {
	// Not parallel: the pull must end within 500 ms of the reconnect it times.
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	link := newReconnectAfterTheAnswer(t, uri)
	consumers, err := ConnectSessionConsumers([]string{link.proxy.URL()}, 0, nil)
	if err != nil {
		t.Fatalf("connect session consumers through the proxy: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.client.AddReconnectHook(link.hook)
	const session = "ses_pull_watch_order"
	agent := contracts.LegacyAgentSubject(session)
	if _, err := consumers.Ensure(context.Background(), session, []string{agent}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	pull := pullSession(t, consumers, session)
	// A message taken shows the pull's request is out and answered on the connection the row
	// cuts next.
	before := publishStored(t, owner, agent, "before the cut")
	if msg := next(t, pull); msg.StreamSeq != before {
		t.Fatalf("before the cut got %d, want %d", msg.StreamSeq, before)
	} else if err := msg.Ack(); err != nil {
		t.Fatalf("ack %d: %v", msg.StreamSeq, err)
	}

	began := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), lostRequestWait)
	defer cancel()
	answers := make(chan lostAnswer, 1)
	go func() {
		_, err := pull.Next(ctx)
		answers <- lostAnswer{err: err, at: time.Now()}
		link.answered()
	}()
	reconnected := link.cut(t)

	answer := testwait.Receive(t, "the pull whose connection was cut to answer", answers)
	took, after := answer.at.Sub(began), answer.at.Sub(reconnected)
	if !errors.Is(answer.err, ErrSessionPullReconnected) || after > lostRequestAfterReconnect || took >= lostRequestWait-lostRequestAfterReconnect {
		t.Fatalf("the pull whose connection was cut under it answered %v, %s after it began and %s after the reconnect; want %v within %s of the reconnect and sooner than %s after it began, not at its %s deadline",
			answer.err, took.Round(time.Millisecond), after.Round(time.Millisecond), ErrSessionPullReconnected, lostRequestAfterReconnect, lostRequestWait-lostRequestAfterReconnect, lostRequestWait)
	}
}

// A read made under a consumer lease while its connection is down sends nothing and answers a
// reconnect refusal at once, without admission or a resend, so the caller can release the lease
// before waiting for the connection.
func TestARequestWithoutAdmissionReturnsItsReconnectRefusalWithoutWaitingOrSending(t *testing.T) {
	t.Parallel()
	const durable = "without-admission"
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("INFO", durable))
	proxy := testnats.StartProxy(t, relay.URL())
	client, err := Connect([]string{proxy.URL()}, answered(t, WithStreamSubjectsRefresh(time.Hour))...)
	if err != nil {
		t.Fatalf("connect the read's client: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	relay.Arm(0)
	reconnecting := conn.StatusChanged(nats.RECONNECTING)
	proxy.Cut()
	if conn.Status() != nats.RECONNECTING {
		testwait.Receive(t, "the read's connection to report RECONNECTING", reconnecting)
	}
	conn.RemoveStatusListener(reconnecting)

	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	waited := client.reconnectWaits.Load()
	var calls atomic.Int64
	returned := make(chan error, 1)
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		proxy.Restore()
		testwait.Receive(t, "the no-admission read's goroutine to finish", done)
	})
	go func() {
		defer close(done)
		_, err := RequestOnConnectionWithoutWait(ctx, client, func(call context.Context) (*nats.ConsumerInfo, error) {
			calls.Add(1)
			return client.JS().ConsumerInfo(Stream, durable, nats.Context(call))
		})
		returned <- err
	}()
	err = testwait.Receive(t, "the no-admission read to refuse while its connection is still down", returned)
	if !errors.Is(err, ErrReconnecting) || !sentNothingWhileDown(ctx, err) || errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the no-admission read answered %v; want a reconnect refusal that sent nothing, not an in-flight loss", err)
	}
	if ctx.Err() != nil || conn.Status() != nats.RECONNECTING {
		t.Fatalf("control: the caller ended (%v) or the connection returned (%s) before the read refused", ctx.Err(), conn.Status())
	}
	if got := client.reconnectWaits.Load(); got != waited {
		t.Fatalf("the no-admission read entered the reconnect wait: count %d, was %d", got, waited)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("the no-admission read made its request %d times while its connection was down, want none", got)
	}
	if got := relay.Sent(); got != 0 {
		t.Fatalf("the disconnected no-admission read sent %d requests, want none", got)
	}
}

// The watch must be taken before the send hook: a reconnect completed inside that hook has
// already dropped the watched connection's requests before the read begins waiting for its reply.
func TestARequestWithoutAdmissionKeepsItsWatchAcrossAReconnectBeforeSend(t *testing.T) {
	t.Parallel()
	const durable = "without-admission-watch"
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("INFO", durable))
	// The caller must outlive testwait.Receive's GiveUpAt alarm.
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	var hookConn atomic.Pointer[nats.Conn]
	var cut sync.Once
	client, err := Connect([]string{relay.URL()}, answered(t, WithStreamSubjectsRefresh(time.Hour),
		WithBeforeRequestSend(func() {
			conn := hookConn.Load()
			if conn == nil {
				return
			}
			cut.Do(func() {
				connected := conn.StatusChanged(nats.CONNECTED)
				defer conn.RemoveStatusListener(connected)
				relay.Drop()
				select {
				case <-connected:
				case <-ctx.Done():
				}
			})
		}))...)
	if err != nil {
		t.Fatalf("connect the watched read's client: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	before := conn.Stats().Reconnects
	hookConn.Store(conn)
	relay.Arm(1)
	returned := make(chan error, 1)
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the watched no-admission read's goroutine to finish", done)
	})
	go func() {
		defer close(done)
		_, err := RequestOnConnectionWithoutWait(ctx, client, func(call context.Context) (*nats.ConsumerInfo, error) {
			return client.JS().ConsumerInfo(Stream, durable, nats.Context(call))
		})
		returned <- err
	}()
	err = testwait.Receive(t, "the no-admission read to report the reconnect completed inside its pre-send hook", returned)
	if !errors.Is(err, ErrRequestLostWithConnection) || errors.Is(err, ErrReconnecting) {
		t.Fatalf("the no-admission read answered %v after its pre-send reconnect, want the watched in-flight loss", err)
	}
	if ctx.Err() != nil || conn.Stats().Reconnects == before {
		t.Fatalf("control: the caller ended (%v) or the pre-send reconnect never completed", ctx.Err())
	}
}

// heldFlushClock holds flushWithin after nats.go has returned from FlushWithContext, but before
// confirmFlushed can inspect its error. Only the first timeout armed after arm is held.
type heldFlushClock struct {
	clock.Clock
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (c *heldFlushClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	child, cancel := c.Clock.WithTimeout(ctx, d)
	if !c.armed.CompareAndSwap(true, false) {
		return child, cancel
	}
	return child, func() {
		close(c.entered)
		<-c.release
		cancel()
	}
}

func (c *heldFlushClock) unblock() {
	c.once.Do(func() { close(c.release) })
}

type heldFlushLink struct {
	client net.Conn
	server net.Conn
}

// heldFlushRelay drops the selected request and holds its following PING on the same link. The
// PING's arrival proves FlushWithContext registered its pending flush before the link is cut.
// forward passes the selected request on instead of dropping it, so its reply can come before the
// cut; refuse closes every link the client dials, so a reconnect cannot finish. replied reports
// the selected request's reply once the relay has written it to the client, with how many messages
// (MSG and HMSG) it had written on that link by then, the reply included: the relay knows the reply
// by the request's reply subject, whatever else the server sends the client.
type heldFlushRelay struct {
	url      string
	subject  string
	armed    atomic.Bool
	forward  atomic.Bool
	refuse   atomic.Bool
	sends    atomic.Int64
	pending  chan heldFlushLink
	replied  chan uint64
	stop     chan struct{}
	stopOnce sync.Once

	mu        sync.Mutex
	reply     string
	replyOnce sync.Once
}

func startHeldFlushRelay(t *testing.T, target, subject string) *heldFlushRelay {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("parse NATS URL %q: %v", target, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for held flush relay: %v", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	r := &heldFlushRelay{
		url:     relayed.String(),
		subject: subject,
		pending: make(chan heldFlushLink, 1),
		replied: make(chan uint64, 1),
		stop:    make(chan struct{}),
	}
	t.Cleanup(func() {
		r.stopOnce.Do(func() { close(r.stop) })
		_ = listener.Close()
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			if r.refuse.Load() {
				_ = client.Close()
				continue
			}
			upstream, err := net.Dial("tcp", server.Host)
			if err != nil {
				_ = client.Close()
				continue
			}
			go r.relay(client, upstream)
		}
	}()
	return r
}

func (r *heldFlushRelay) relay(client, server net.Conn) {
	defer client.Close()
	defer server.Close()
	go func() {
		r.down(client, server)
		_ = client.Close()
	}()
	reader := bufio.NewReader(client)
	dropped := false
	for {
		line, payload, fields, err := testnats.ReadMessage(reader, "PUB", "HPUB")
		if err != nil {
			return
		}
		isPub := len(fields) >= 3 && (strings.EqualFold(fields[0], "PUB") || strings.EqualFold(fields[0], "HPUB"))
		if isPub && r.armed.Load() && fields[1] == r.subject {
			if r.sends.Add(1) == 1 {
				dropped = true
				if !r.forward.Load() {
					continue
				}
				r.noteReply(fields)
			}
		}
		if dropped && len(fields) == 1 && strings.EqualFold(fields[0], "PING") {
			select {
			case r.pending <- heldFlushLink{client: client, server: server}:
			case <-r.stop:
				return
			}
			<-r.stop
			return
		}
		if _, err := server.Write(append(line, payload...)); err != nil {
			return
		}
	}
}

// noteReply notes the reply subject of the selected request it forwards, from its PUB or HPUB line
// (fields), before the request reaches the server, so no reply can come first.
func (r *heldFlushRelay) noteReply(fields []string) {
	// `PUB <subject> <reply> <bytes>` and `HPUB <subject> <reply> <header bytes> <bytes>`.
	if (strings.EqualFold(fields[0], "PUB") && len(fields) == 4) || (strings.EqualFold(fields[0], "HPUB") && len(fields) == 5) {
		r.mu.Lock()
		r.reply = fields[2]
		r.mu.Unlock()
	}
}

// down relays what the server sends to client, a protocol line at a time, counting the messages
// (MSG and HMSG) it writes, and reports the selected request's reply through replied once written.
func (r *heldFlushRelay) down(client, server net.Conn) {
	reader := bufio.NewReader(server)
	var msgs uint64
	for {
		line, payload, fields, err := testnats.ReadMessage(reader, "MSG", "HMSG")
		if err != nil {
			return
		}
		if _, err := client.Write(append(line, payload...)); err != nil {
			return
		}
		isMsg := len(fields) >= 4 && (strings.EqualFold(fields[0], "MSG") || strings.EqualFold(fields[0], "HMSG"))
		if !isMsg {
			continue
		}
		msgs++
		r.mu.Lock()
		reply := r.reply
		r.mu.Unlock()
		if reply != "" && fields[1] == reply {
			r.replyOnce.Do(func() { r.replied <- msgs })
		}
	}
}

// A stored read and a core request both confirm their publish with a flush. A link cut that ends
// that flush, and a close of the running client's connection, are the loss of the connection the
// request went out on, sent (publishConfirmedOn), whether the connection has reconnected or still
// reconnects when the error is named; a caller whose context ended keeps its context's error.
func TestAStoredReadNamesAnInterruptedFlush(t *testing.T) {
	t.Parallel()
	interruptedFlushCases(t, false)
}

func TestACoreRequestNamesAnInterruptedFlush(t *testing.T) {
	t.Parallel()
	interruptedFlushCases(t, true)
}

// interruptedFlushRow is one way a request's confirming flush ends: the relay drops the request
// (or, with reply, passes it on and lets its reply reach the inbox first) and holds the flush's
// PING, then the row cuts the link (or, with close, closes the connection). With refuse the relay
// closes every redial, so the connection still reconnects when the error is named; with cancel the
// caller's context ends after the reconnect, before the error is named.
type interruptedFlushRow struct {
	name   string
	reply  bool
	refuse bool
	close  bool
	cancel bool
}

func interruptedFlushCases(t *testing.T, core bool) {
	t.Helper()
	const replyData = "held-flush-answer"
	for _, row := range []interruptedFlushRow{
		{name: "reconnected"},
		{name: "queued reply, reconnected", reply: true},
		{name: "still reconnecting", refuse: true},
		{name: "queued reply, still reconnecting", reply: true, refuse: true},
		{name: "explicit close", close: true},
		{name: "context ended after the reconnect", cancel: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, err := ConnectOwningStream([]string{uri})
			if err != nil {
				t.Fatalf("connect stream owner: %v", err)
			}
			t.Cleanup(owner.Close)
			subject := storedMessageAPI
			if core {
				subject = "notifications.test.held-flush"
			}
			if row.reply {
				if core {
					_, err = owner.Connection().Subscribe(subject, func(msg *nats.Msg) {
						_ = msg.Respond([]byte(replyData))
					})
					if err != nil {
						t.Fatalf("subscribe the core responder: %v", err)
					}
					if err := owner.Connection().FlushWithContext(testnats.Context(t)); err != nil {
						t.Fatalf("flush the core responder: %v", err)
					}
				} else if _, err := owner.JS().Publish(KeptRoleSubject("held-flush"), []byte(replyData)); err != nil {
					t.Fatalf("store the lane's reply: %v", err)
				}
			}
			relay := startHeldFlushRelay(t, uri, subject)
			gate := &heldFlushClock{Clock: clock.Real(), entered: make(chan struct{}), release: make(chan struct{})}
			// Keep periodic PINGs out of this fixture: the first PING after its dropped PUB
			// must be the confirming flush, not nats.go's keepalive.
			client, err := Connect([]string{relay.url}, WithWindowClock(gate), WithPromptReconnect(),
				WithStreamSubjectsRefresh(time.Hour), WithSilentCutDetection(), WithSilentCutPingInterval(time.Duration(1<<63-1)))
			if err != nil {
				t.Fatalf("connect through held flush relay: %v", err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(gate.unblock)
			conn := client.Connection()
			before := conn.Stats().Reconnects
			subscriptionsBefore := conn.NumSubscriptions()
			connected := conn.StatusChanged(nats.CONNECTED)
			defer conn.RemoveStatusListener(connected)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			relay.forward.Store(row.reply)
			relay.armed.Store(true)
			gate.armed.Store(true)
			type answer struct {
				data string
				err  error
			}
			answers := make(chan answer, 1)
			go func() {
				if core {
					msg, err := client.RequestCore(ctx, subject, conn.NewInbox(), nil)
					if err != nil {
						answers <- answer{err: err}
					} else {
						answers <- answer{data: string(msg.Data)}
					}
				} else {
					msg, err := client.LastStoredMessage(ctx, KeptRoleSubject("held-flush"))
					answers <- answer{data: string(msg.Data), err: err}
				}
			}()
			link := testwait.Receive(t, "the request's pending PING", relay.pending)
			if row.reply {
				if subscriptions := conn.NumSubscriptions(); subscriptions != subscriptionsBefore+1 {
					t.Fatalf("the request connection has %d subscriptions, want exactly one more than its initial %d", subscriptions, subscriptionsBefore)
				}
				// The relay counts the messages it writes to this connection, which has used one
				// link through it (checked below), and names how many it had written once it wrote
				// the reply; once the connection's read loop has taken that many, it is handing the
				// reply to the request's subscription, which it finishes before it processes EOF and
				// reconnects after the cut.
				// A count alone would not do: a late answer to the client's connect-time read of the
				// stream's subjects can reach its response subscription in the same window.
				replyAt := testwait.Receive(t, "the relay to write the request's reply to the client", relay.replied)
				testwait.Until(t, "the request connection to take the reply (the last read is the messages it took)", func() (uint64, bool) {
					in := conn.Stats().InMsgs
					return in, in >= replyAt
				})
				// nats.go counts a reconnect once the new link's socket is up, before it reads a
				// message on it, so none counted now means every message the connection took came
				// over the one link the relay counted.
				if reconnects := conn.Stats().Reconnects; reconnects != 0 {
					t.Fatalf("control: the connection reconnected %d times before it took the reply, so the relay's count of one link is not the connection's", reconnects)
				}
			}
			relay.refuse.Store(row.refuse)
			if row.close {
				conn.Close()
			} else {
				_ = link.client.Close()
				_ = link.server.Close()
			}
			testwait.Receive(t, "the interrupted flush to return", gate.entered)
			switch {
			case row.close:
			case row.refuse:
				// nats.go counts a refused redial in Reconnects before its handshake fails, so the
				// count is racy here; the status is the sound check, since no refused redial reaches
				// CONNECTED.
				if status := conn.Status(); status != nats.RECONNECTING {
					t.Fatalf("with every redial refused the connection is %v, want RECONNECTING", status)
				}
			default:
				testwait.Receive(t, "the same connection to reconnect", connected)
				if client.Connection() != conn || conn.Stats().Reconnects <= before {
					t.Fatal("the original connection did not reconnect in place")
				}
			}
			if row.cancel {
				cancel()
			}
			gate.unblock()
			got := testwait.Receive(t, "the request to return", answers)
			err = got.err
			switch {
			case row.reply:
				if err != nil || got.data != replyData {
					t.Fatalf("interrupted flush with a queued reply = %q, %v; want %q without error", got.data, err, replyData)
				}
			case row.cancel:
				if !errors.Is(err, context.Canceled) || !errors.Is(err, nats.ErrConnectionClosed) ||
					errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) {
					t.Fatalf("interrupted flush whose caller ended = %v; want context.Canceled retaining nats.ErrConnectionClosed, with neither name", err)
				}
			default:
				if !errors.Is(err, ErrRequestLostWithConnection) || RequestUnsent(err) ||
					errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, ErrReconnecting) {
					t.Fatalf("interrupted flush = %v; want ErrRequestLostWithConnection, sent, and not nats.ErrConnectionClosed, which a caller reads as lasting", err)
				}
			}
			if got := relay.sends.Load(); got != 1 {
				t.Fatalf("the request was sent %d times; want exactly one, since it may have been sent", got)
			}
		})
	}
}

// pausedFlushClock holds a confirmed publish between its publish and its flush: the first timeout
// armed on it after arm, the flush's (flushWithin), waits in WithTimeout until release, before
// nats.go's FlushWithContext sends the flush's PING.
type pausedFlushClock struct {
	clock.Clock
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (c *pausedFlushClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if c.armed.CompareAndSwap(true, false) {
		close(c.entered)
		<-c.release
	}
	return c.Clock.WithTimeout(ctx, d)
}

func (c *pausedFlushClock) unblock() {
	c.once.Do(func() { close(c.release) })
}

// flushAfterDropWindow is the window of each request the flush-after-drop rows make: a request
// whose flush waits for the reconnect the cut refuses answers only at its end, so an answer before
// it is one the loss gave. It is long enough that no other step of a row on a loaded machine comes
// near it.
const flushAfterDropWindow = 30 * time.Second

// A confirmed request whose connection drops after its publish was written and before its flush
// is sent answers the loss of that connection (ErrRequestLostWithConnection), sent, at the drop:
// nats.go fails only the flushes pending when it reports the drop, and a flush sent while it
// reconnects waits for the connection, which a caller that holds a lock across the request
// (WithLockHeld) would wait for with that lock held. The loss does not match
// nats.ErrConnectionClosed, which the listener's self-health and the KV watcher read as a
// connection closed for good. The rows are the three requests (confirmedRequestForms) and the
// stored read again under its caller's lock (WithLockHeld). Each row holds its request at its
// flush (pausedFlushClock) until the hold has withheld the server's answer to it, so the publish
// reached the server; it then cuts the link and refuses every redial (ReplyHold.Cut), waits for
// the connection to read RECONNECTING, and lets the flush go. The request must answer before its
// own window, flushAfterDropWindow, ends; every other wait is the test's own deadline (testwait).
//
// The negative controls are publishConfirmedOn flushing under the caller's context alone, not
// under the watch of its connection, where each row's flush waits out its window for a reconnect
// the cut refuses, and publishConfirmedOn wrapping nats.ErrConnectionClosed into the loss of a
// flush the watch ended; each row fails at its check of the answer.
func TestAConfirmedRequestWhoseFlushFollowsTheDropAnswersTheLossAtTheDrop(t *testing.T) {
	t.Parallel()
	forms := confirmedRequestForms("ses_flush_after_drop")
	// The stored read again, as cmd/listener's kept-role sweep makes it across a role's keep guard:
	// under its caller's lock (WithLockHeld).
	read := slices.IndexFunc(forms, func(form confirmedRequestForm) bool { return form.name == "stored read" })
	if read < 0 {
		t.Fatal(`confirmedRequestForms has no form named "stored read"`)
	}
	locked := forms[read]
	locked.name, locked.mark = "stored read under its caller's lock", WithLockHeld
	for _, form := range append(forms, locked) {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, err := ConnectOwningStream([]string{uri})
			if err != nil {
				t.Fatalf("connect the stream's owner: %v", err)
			}
			t.Cleanup(owner.Close)
			form.setUp(t, owner)
			hold := testnats.StartReplyHold(t, uri)
			gate := &pausedFlushClock{Clock: clock.Real(), entered: make(chan struct{}), release: make(chan struct{})}
			client, err := Connect([]string{hold.URL()}, WithWindowClock(gate), WithStreamSubjectsRefresh(time.Hour))
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(gate.unblock)
			conn := client.Connection()
			held := hold.Hold(form.prefix)
			ctx, cancel := context.WithTimeout(form.marked(context.Background()), flushAfterDropWindow)
			defer cancel()
			gate.armed.Store(true)
			answers := make(chan error, 1)
			go func() { answers <- form.call(ctx, client) }()
			testwait.Receive(t, "the request's flush", gate.entered)
			testwait.Receive(t, "the hold's withholding of the server's answer to the request", held.Withheld())
			hold.Cut()
			t.Cleanup(hold.Restore)
			testwait.Until(t, "the connection to read RECONNECTING once the hold was cut (the last read is its status)", func() (nats.Status, bool) {
				status := conn.Status()
				return status, status == nats.RECONNECTING
			})
			gate.unblock()
			got := testwait.Receive(t, "the request's answer", answers)
			if !errors.Is(got, ErrRequestLostWithConnection) || errors.Is(got, nats.ErrConnectionClosed) || RequestUnsent(got) || ctx.Err() != nil {
				t.Fatalf("a request whose flush followed the drop answered %v (its window ended: %v), want ErrRequestLostWithConnection, sent, and not nats.ErrConnectionClosed, before its window ended", got, ctx.Err())
			}
		})
	}
}

// A confirmed request whose answer from the server is already in its inbox when its connection
// drops between its publish and its flush answers that answer, not the loss: the server took the
// request in and answered it, and the request reads its inbox at the loss (readyReply, and
// PendingForward.Wait for a stored forward, whose acknowledgement wins over the loss). Each row
// holds the request at its flush (pausedFlushClock), waits until the hold has forwarded the
// server's answer to the request to the client (ReplyHold.WatchReply, which knows the answer by the
// request's reply subject), and flushes the connection: the PONG of that flush reaches the client
// behind the answer, and nats.go's read loop hands a message to its subscription before it reads
// the next, so the flush's answer says the request's inbox holds it. A flush sent before the answer
// came says nothing, since the server can answer the flush first, and neither does a count of the
// messages the connection took, since a late answer to the client's own read of the stream's
// subjects when it connected can come in the same window. The row then cuts the link, waits for
// RECONNECTING, restores the link, waits for the reconnect, and lets the flush go. Every wait is the
// test's own deadline (testwait), and the request runs under it too, through testnats.Context, which
// shows a deadline even under -timeout 0, as a stored forward needs: a request that answers the
// loss fails the row by its answer, however long the cut and the reconnect take.
//
// The negative control is a stored forward whose flush the loss ended answering that loss
// without reading its inbox (startStoredForward), where the stored forward row fails.
func TestAConfirmedRequestWhoseAnswerIsInItsInboxAtTheDropAnswersIt(t *testing.T) {
	t.Parallel()
	for _, form := range confirmedRequestForms("ses_answer_in_inbox") {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, err := ConnectOwningStream([]string{uri})
			if err != nil {
				t.Fatalf("connect the stream's owner: %v", err)
			}
			t.Cleanup(owner.Close)
			form.setUp(t, owner)
			hold := testnats.StartReplyHold(t, uri)
			gate := &pausedFlushClock{Clock: clock.Real(), entered: make(chan struct{}), release: make(chan struct{})}
			client, err := Connect([]string{hold.URL()}, WithWindowClock(gate), WithStreamSubjectsRefresh(time.Hour))
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(gate.unblock)
			conn := client.Connection()
			reconnects := conn.Stats().Reconnects
			answered := hold.WatchReply(form.prefix)
			ctx := testnats.Context(t)
			gate.armed.Store(true)
			answers := make(chan error, 1)
			go func() { answers <- form.call(ctx, client) }()
			testwait.Receive(t, "the request's flush", gate.entered)
			testwait.Receive(t, "the hold to forward the server's answer to the request to the client", answered)
			flushConn(t, "the client's connection once the answer came", conn)
			hold.Cut()
			testwait.Until(t, "the connection to read RECONNECTING once the hold was cut (the last read is its status)", func() (nats.Status, bool) {
				status := conn.Status()
				return status, status == nats.RECONNECTING
			})
			hold.Restore()
			testwait.Until(t, "the client to reconnect through the hold (the last read is its reconnect count)", func() (uint64, bool) {
				count := conn.Stats().Reconnects
				return count, count > reconnects && conn.IsConnected()
			})
			gate.unblock()
			got := testwait.Receive(t, "the request's answer", answers)
			if got != nil {
				t.Fatalf("a request whose answer was in its inbox when its connection dropped before its flush answered %v (the loss: %t, unsent: %t), want the server's answer", got, errors.Is(got, ErrRequestLostWithConnection), RequestUnsent(got))
			}
		})
	}
}

// confirmedRequestForm is one of the requests whose publish a flush confirms (publishConfirmedOn),
// as the rows above and below make it.
type confirmedRequestForm struct {
	name string
	// prefix is the subject the request is sent on, whose answer a hold can withhold.
	prefix string
	// setUp prepares the server for the request and returns served, which reports, once the request
	// has answered, how many times the server took the request in (reachedServer).
	setUp func(t *testing.T, owner *Client) (served func(t *testing.T, client *Client) int)
	call  func(ctx context.Context, client *Client) error
	// retries is whether the call makes its request again once its connection is back, after its
	// request answered that it sent nothing (sentNothingWhileDown); a stored forward answers that.
	retries bool
	// mark, when set, marks the request's context, as a caller that holds a lock across it does.
	mark func(context.Context) context.Context
}

// marked is ctx as the form's caller marks it.
func (f confirmedRequestForm) marked(ctx context.Context) context.Context {
	if f.mark == nil {
		return ctx
	}
	return f.mark(ctx)
}

// confirmedRequestForms are the three requests whose publish a flush confirms: a stored read, a
// stored forward to session's agent subject and a core request. Each form's served counts what
// reached the server, each as the server shows it: the stored reads a subscription of the owner's
// on the stored-message API saw that name the read's subject, the copies of the forward the stream
// holds, and the requests the core responder took.
func confirmedRequestForms(session string) []confirmedRequestForm {
	return []confirmedRequestForm{
		{
			name:   "stored read",
			prefix: storedMessageAPI,
			setUp: func(t *testing.T, owner *Client) func(*testing.T, *Client) int {
				if _, err := owner.JS().Publish(KeptRoleSubject("flush-after-drop"), []byte(`{"copy":1}`)); err != nil {
					t.Fatalf("store a kept copy: %v", err)
				}
				reads := make(chan *nats.Msg, 64)
				if _, err := owner.Connection().ChanSubscribe(storedMessageAPI, reads); err != nil {
					t.Fatalf("subscribe the owner to the stored-message API: %v", err)
				}
				flushConn(t, "the owner's subscription to the stored-message API", owner.Connection())
				return func(t *testing.T, client *Client) int {
					reachedServer(t, client, owner)
					served := 0
					for {
						select {
						case read := <-reads:
							if bytes.Contains(read.Data, []byte(KeptRoleSubject("flush-after-drop"))) {
								served++
							}
						default:
							return served
						}
					}
				}
			},
			call: func(ctx context.Context, client *Client) error {
				_, err := client.LastStoredMessage(ctx, KeptRoleSubject("flush-after-drop"))
				return err
			},
			retries: true,
		},
		{
			name:   "stored forward",
			prefix: contracts.LegacyAgentSubject(session),
			setUp: func(_ *testing.T, owner *Client) func(*testing.T, *Client) int {
				return func(t *testing.T, client *Client) int {
					// The client's own acknowledged publish to the stream, made on the connection the
					// forward would have gone out on, is stored after anything the client sent before it.
					if client.Connection().IsConnected() {
						if _, err := client.JS().Publish(KeptRoleSubject("forward-barrier"), []byte(`{}`), nats.Context(testwait.Context(t))); err != nil {
							t.Fatalf("publish the client's barrier to the stream: %v", err)
						}
					}
					_, err := owner.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(session))
					switch {
					case err == nil:
						return 1
					case errors.Is(err, nats.ErrMsgNotFound):
						return 0
					}
					t.Fatalf("read the stream's copy of the forward: %v", err)
					return 0
				}
			},
			call: func(ctx context.Context, client *Client) error {
				item := contracts.Envelope{EventID: "evt-flush-after-drop", Topic: contracts.LegacyAgentSubject(session)}
				forward, err := client.StartRequestStoredWithin(ctx, contracts.LegacyAgentSubject(session), item, "flush-after-drop-1", Keep{})
				if err != nil {
					return err
				}
				_, err = forward.Wait()
				return err
			},
		},
		{
			name:   "core request",
			prefix: "notifications.test.flush-after-drop",
			setUp: func(t *testing.T, owner *Client) func(*testing.T, *Client) int {
				var taken atomic.Int64
				if _, err := owner.Connection().Subscribe("notifications.test.flush-after-drop", func(msg *nats.Msg) {
					taken.Add(1)
					_ = msg.Respond([]byte("answer"))
				}); err != nil {
					t.Fatalf("subscribe the core responder: %v", err)
				}
				flushConn(t, "the core responder", owner.Connection())
				// The responder counts a request before it answers it, and answers the requests of
				// one subscription in order, so once the request has its answer the count holds
				// every request before it.
				return func(t *testing.T, client *Client) int {
					reachedServer(t, client, owner)
					return int(taken.Load())
				}
			},
			call: func(ctx context.Context, client *Client) error {
				_, err := client.RequestCore(ctx, "notifications.test.flush-after-drop", client.Connection().NewInbox(), nil)
				return err
			},
			retries: true,
		},
	}
}

// flushConn flushes conn within the test's deadline, failing the test naming what the flush was for.
// The context is testnats.Context, which shows a deadline even under -timeout 0, as nats.go's
// FlushWithContext requires.
func flushConn(t *testing.T, what string, conn *nats.Conn) {
	t.Helper()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush %s: %v", what, err)
	}
}

// reachedServer makes what client sent before it reach owner's subscriptions: a flush of client's
// connection, while it is up, returns once the server has handed on everything client sent before
// it, and a flush of owner's then returns once owner has taken in what the server handed it.
func reachedServer(t *testing.T, client, owner *Client) {
	t.Helper()
	if conn := client.Connection(); conn.IsConnected() {
		flushConn(t, "the client's connection", conn)
	}
	flushConn(t, "the owner's connection", owner.Connection())
}

// A confirmed request whose connection is lost after the watch of it was taken and before its
// publish sends nothing under that watch: its publish and its flush run under the context the
// watch ends at the loss (publishConfirmedOn), so the request answers as one whose connection was
// lost before its send (unsentAtLoss), even where the connection is back by its publish, and not
// as one sent on the connection that came back. A request (requestConfirmed, RequestCore) then
// makes itself again on that connection and answers its reply; a stored forward answers that it
// sent nothing (ErrReconnecting), which its caller reads as a forward not known to have left the
// process. Each row holds the request as its confirmed publish begins (beforeConfirmedPublish),
// drops the connection through the hold, waits for the client to reconnect, and lets the request
// go once the watch has ended.
//
// A request made under its caller's lock (WithLockHeld) makes itself again only through its wait
// for its connection, which under the lock waits for nothing (connForRequest): with the connection
// back, it is sent again at once and answers its reply, as the unmarked rows do; with the
// connection still down, it answers the loss at once, unsent, and sends nothing. Those rows are the
// stored read and the core request (a forward does not make itself again). A still-down row cuts
// the link and refuses every redial (ReplyHold.Cut) instead of dropping it, and lets the request go
// once the connection reads down. Every request must answer before its own window,
// flushAfterDropWindow, ends; every other wait is the test's own deadline (testwait).
//
// Each row also measures what reached the server once the request has answered (the forms'
// served): exactly once for a request that made itself again on a connection that came back, and
// never otherwise; and how many confirmed publishes the request began: the held one, and one more
// only for a request that made itself again.
//
// The negative controls are, first, publishConfirmedOn making the publish under the caller's
// context rather than the watch's, where a request is sent on the connection that came back and
// answers the loss, sent, unless the server's reply is already in its inbox (readyReply), and
// begins one confirmed publish only; second, publishConfirmedOn making the publish under the watch
// that ended and then answering that it sent nothing, where the server takes the request in once
// more than it should; and third, connForRequest waiting for the connection under the caller's
// lock, where each still-down row waits out its window. Each reconnecting row fails the first two,
// and each still-down row the third. A still-down row passes the first two: with the connection
// down, nats.go refuses the publish (`bus: NATS is reconnecting`), and the request's wait for its
// connection answers the same loss.
func TestAConfirmedRequestWhoseConnectionIsLostBeforeItsPublishSendsNothingUnderThatWatch(t *testing.T) {
	t.Parallel()
	type lossCase struct {
		form confirmedRequestForm
		// down is whether the connection stays down, every redial refused, when the request is let
		// go.
		down bool
	}
	var cases []lossCase
	for _, form := range confirmedRequestForms("ses_lost_before_publish") {
		cases = append(cases, lossCase{form: form})
		if form.retries {
			back, down := form, form
			back.name, back.mark = form.name+" under its caller's lock, its connection back", WithLockHeld
			down.name, down.mark = form.name+" under its caller's lock, its connection still down", WithLockHeld
			cases = append(cases, lossCase{form: back}, lossCase{form: down, down: true})
		}
	}
	for _, lost := range cases {
		form := lost.form
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, err := ConnectOwningStream([]string{uri})
			if err != nil {
				t.Fatalf("connect the stream's owner: %v", err)
			}
			t.Cleanup(owner.Close)
			served := form.setUp(t, owner)
			hold := testnats.StartReplyHold(t, uri)
			client, err := Connect([]string{hold.URL()}, WithStreamSubjectsRefresh(time.Hour))
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			conn := client.Connection()
			entered, release := make(chan struct{}), make(chan struct{})
			var first, released sync.Once
			var attempts atomic.Int64
			letGo := func() { released.Do(func() { close(release) }) }
			t.Cleanup(letGo)
			begins := func(requestCtx context.Context) {
				attempts.Add(1)
				held := false
				first.Do(func() { held = true })
				if !held {
					return
				}
				close(entered)
				<-release
				<-requestCtx.Done()
			}
			client.beforeConfirmedPublish.Store(&begins)
			t.Cleanup(func() { client.beforeConfirmedPublish.Store(nil) })
			reconnects := conn.Stats().Reconnects
			ctx, cancel := context.WithTimeout(form.marked(context.Background()), flushAfterDropWindow)
			defer cancel()
			answers := make(chan error, 1)
			go func() { answers <- form.call(ctx, client) }()
			testwait.Receive(t, "the request's confirmed publish to begin", entered)
			if lost.down {
				hold.Cut()
				t.Cleanup(hold.Restore)
				testwait.Until(t, "the connection to read RECONNECTING once the hold was cut (the last read is its status)", func() (nats.Status, bool) {
					status := conn.Status()
					return status, status == nats.RECONNECTING
				})
			} else {
				hold.Drop()
				testwait.Until(t, "the client to reconnect through the hold (the last read is its reconnect count)", func() (uint64, bool) {
					count := conn.Stats().Reconnects
					return count, count > reconnects && conn.IsConnected()
				})
			}
			letGo()
			got := testwait.Receive(t, "the request's answer", answers)
			// wantServed is how many times the server must have taken the request in, and
			// wantAttempts how many confirmed publishes the request must have begun: the held one,
			// which sends nothing, and on a connection that came back one more for a request that
			// makes itself again.
			wantServed, wantAttempts := 0, int64(1)
			switch {
			case lost.down:
				if !errors.Is(got, ErrRequestLostWithConnection) || !RequestUnsent(got) || errors.Is(got, nats.ErrConnectionClosed) || ctx.Err() != nil {
					t.Errorf("a request made under its caller's lock whose connection was lost before its publish and is still down answered %v (its window ended: %v), want the loss, unsent, and not nats.ErrConnectionClosed, before its window ended", got, ctx.Err())
				}
			case form.retries:
				wantServed, wantAttempts = 1, 2
				if got != nil || ctx.Err() != nil {
					t.Errorf("a request whose connection was lost before its publish answered %v (its window ended: %v), want its reply, the request made again on the connection that came back", got, ctx.Err())
				}
			default:
				if !(errors.Is(got, ErrReconnecting) || (errors.Is(got, ErrRequestLostWithConnection) && RequestUnsent(got))) || ctx.Err() != nil {
					t.Errorf("a forward whose connection was lost before its publish answered %v (its window ended: %v), want ErrReconnecting or the loss, unsent", got, ctx.Err())
				}
			}
			if took := served(t, client); took != wantServed {
				t.Errorf("the server took in the request %d times, want %d: the publish held as the connection was lost must send nothing", took, wantServed)
			}
			if began := attempts.Load(); began != wantAttempts {
				t.Errorf("the request began %d confirmed publishes, want %d: the held one, which sends nothing, and one more only for a request that makes itself again on a connection that came back", began, wantAttempts)
			}
		})
	}
}
