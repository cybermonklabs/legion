package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

// lostRequestWait is the deadline the rows below give the request whose connection is cut: the
// listener's sessionConsumerCallTimeout, the wait a relay restart's calls hold.
const lostRequestWait = 5 * time.Second

// lostRequestAfterReconnect bounds how long after the reconnect a request lost with its
// connection may take to fail: the client's connection event and one check of the connection,
// with room for a loaded test machine, and far inside lostRequestWait.
const lostRequestAfterReconnect = 500 * time.Millisecond

// awaitRelaySent waits until relay has counted want sends of its subject since it was armed.
func awaitRelaySent(t *testing.T, relay *testnats.UnansweredRelay, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the relay to count %d sends of %s", want, relay.Subject()), func() (int, bool) {
		sent := relay.Sent()
		return sent, sent >= want
	})
}

// awaitFlushedSinceDrop waits until the server's answer to the flush behind the request relay
// dropped is in the client's socket (testnats.UnansweredRelay.FlushedSinceDrop), so a cut made
// after it finds the publish confirmed and the call waiting on its reply rather than on its flush,
// which nats.go would fail at the cut on its own.
func awaitFlushedSinceDrop(t *testing.T, relay *testnats.UnansweredRelay) {
	t.Helper()
	testwait.Until(t, "the server's answer to the flush behind the dropped "+relay.Subject(), func() (bool, bool) {
		flushed := relay.FlushedSinceDrop()
		return flushed, flushed
	})
}

// lostAnswer is what a call whose request a row lost answered, and when.
type lostAnswer struct {
	err error
	at  time.Time
}

// reconnectMoments is when the wait of cutAndAwaitReconnect read a reconnect: notYet, the start of
// the last read of the reconnect count that still found the count it had before the cut, or the
// cut's start when none did, and seen, the end of the first read that found the count changed.
// The reconnect came after notYet and by seen.
type reconnectMoments struct {
	notYet, seen time.Time
}

// cutAndAwaitReconnect cuts every link of relay once its dropped request is out, waits until conn
// has reconnected through it, and returns when the wait read the reconnect (reconnectMoments). A
// row times what follows the reconnect from notYet, as the answer's lostRequestAfterReconnect, and
// the reconnect itself to seen, as a quarter of a read's bound. These bases make both checks
// conservative: conn.Stats can block on nats.go's connection lock through the handshake, so the
// difference from the reconnect can include that wait as well as the polling pace.
//
// The wait reads the reconnect as the first rise of conn's reconnect count, which nats.go makes as
// an attempt's dial connects, before its handshake (nats.go v1.55.0 doReconnect). So before the cut
// it gives conn's handshakes a bound of the test's own (testnats.OwnConnectTimeout) in place of the
// client's 5 s connect timeout: the attempt whose dial it reads then ends at its handshake's
// answer, never at that timeout with the reconnect left to a later attempt the count does not show.
func cutAndAwaitReconnect(t *testing.T, relay *testnats.UnansweredRelay, conn *nats.Conn) reconnectMoments {
	t.Helper()
	testnats.OwnConnectTimeout(t, conn)
	before := conn.Stats().Reconnects
	read := reconnectMoments{notYet: time.Now()}
	relay.Drop()
	testwait.Until(t, "the connection to reconnect through the relay", func() (uint64, bool) {
		at := time.Now()
		reconnects := conn.Stats().Reconnects
		if reconnects == before {
			read.notYet = at
			return reconnects, false
		}
		read.seen = time.Now()
		return reconnects, true
	})
	return read
}

// requireLostAtTheReconnect requires the call to have answered ErrRequestLostWithConnection
// within lostRequestAfterReconnect of the reconnect.
func requireLostAtTheReconnect(t *testing.T, what string, answers <-chan lostAnswer, reconnected time.Time) {
	t.Helper()
	answer := testwait.Receive(t, what+" whose connection was cut to answer", answers)
	after := answer.at.Sub(reconnected)
	if !errors.Is(answer.err, ErrRequestLostWithConnection) || after > lostRequestAfterReconnect {
		t.Fatalf("%s whose connection was cut under it answered %v, %s after the reconnect; want %v within %s of it, not the %s deadline",
			what, answer.err, after.Round(time.Millisecond), ErrRequestLostWithConnection, lostRequestAfterReconnect, lostRequestWait)
	}
}

// loseWithTheConnection arms relay to drop the next send of its subject, makes call within bound on
// conn's client, and cuts relay's links once that send is out: the order of a request whose bytes
// reached the socket and then died with it. It returns when call began, when the wait read conn's
// reconnect (reconnectMoments), and where call's answer comes.
func loseWithTheConnection(t *testing.T, relay *testnats.UnansweredRelay, conn *nats.Conn, bound time.Duration, call func(context.Context) error) (began time.Time, reconnected reconnectMoments, answers <-chan lostAnswer) {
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
	awaitRelaySent(t, relay, 1)
	return began, cutAndAwaitReconnect(t, relay, conn), answered
}

// requireLostWithTheConnection makes call within lostRequestWait on conn's client, loses its
// request with the connection (loseWithTheConnection), and requires call to answer
// ErrRequestLostWithConnection within lostRequestAfterReconnect of the reconnect. It suits a call
// whose request waits on nats.go's response subscription with no flush behind it - a KV read or
// write, a JetStream publish - which nats.go fails at no cut, so the one thing that can end it
// early is the connection watch.
func requireLostWithTheConnection(t *testing.T, relay *testnats.UnansweredRelay, conn *nats.Conn, what string, call func(context.Context) error) {
	t.Helper()
	_, reconnected, answers := loseWithTheConnection(t, relay, conn, lostRequestWait, call)
	requireLostAtTheReconnect(t, what, answers, reconnected.notYet)
}

// lostReadBound is the bound the reads requireLostBeforeHalfItsBound loses are held to: well above
// the reconnect the row cuts its connection into (nats.go dials the same server again after its
// ReconnectWait, which each such row's client sets to shortReconnectWait), which the row requires
// to take at most a quarter of it, so a read that fails before half of it failed at the reconnect
// and not at its bound. A shorter wait between dials only brings the reconnect sooner, so it cannot
// fail that check. roles.Buckets holds its reads to 2 s (readTimeout), a quarter of which, 500 ms,
// leaves the reconnect a narrower margin on a loaded runner than this bound's 2 s; the takeover
// records are read within their caller's context, the claim route's handover window of 10 minutes
// among them.
const lostReadBound = 8 * time.Second

// requireLostBeforeHalfItsBound makes call within bound on conn's client, loses its request with
// the connection (loseWithTheConnection), and requires the reconnect to come within a quarter of
// bound from call's start, timed to the first read that saw it (seen), and call to answer
// ErrRequestLostWithConnection before half of it: a call that fails that soon failed at the
// reconnect, and one that waited for its bound fails the row.
func requireLostBeforeHalfItsBound(t *testing.T, relay *testnats.UnansweredRelay, conn *nats.Conn, what string, bound time.Duration, call func(context.Context) error) {
	t.Helper()
	began, reconnected, answers := loseWithTheConnection(t, relay, conn, bound, call)
	if took := reconnected.seen.Sub(began); took > bound/4 {
		t.Fatalf("the connection reconnected %s after %s began, past a quarter of its %s bound: the row cannot tell a call that failed at the reconnect from one that failed at its bound",
			took.Round(time.Millisecond), what, bound)
	}
	answer := testwait.Receive(t, what+" whose connection was cut to answer", answers)
	if took := answer.at.Sub(began); !errors.Is(answer.err, ErrRequestLostWithConnection) || took >= bound/2 {
		t.Fatalf("%s whose connection was cut under it answered %v, %s after it began and %s after the reconnect; want %v before half its %s bound",
			what, answer.err, took.Round(time.Millisecond), answer.at.Sub(reconnected.notYet).Round(time.Millisecond), ErrRequestLostWithConnection, bound)
	}
}

// A consumer call whose request went out, and whose connection is then cut before the answer
// comes, fails with ErrRequestLostWithConnection at the reconnect rather than waiting out its
// deadline. The relay drops the call's request but passes the flush behind it, so the publish
// is confirmed and the call is waiting on its reply when the link is cut: the order a relay
// restart met on a pod whose link died, where nats.go wakes no sync subscription and the call
// waited the restart's whole 5 s.
func TestAConsumerCallLostWithItsConnectionFailsAtTheReconnect(t *testing.T) {
	// Not parallel: the call must fail within 500 ms of the reconnect it times.
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t, WithConnectTimeout(UntilGiveUp(t)))...)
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
	consumers, err := ConnectSessionConsumers([]string{relay.URL()}, 0, nil, answered(t, WithReconnectWait(shortReconnectWait), WithConnectTimeout(UntilGiveUp(t)))...)
	if err != nil {
		t.Fatalf("connect session consumers through the relay: %v", err)
	}
	t.Cleanup(consumers.Close)
	conn := consumers.client.Connection()

	relay.Arm(1)
	ctx, cancel := context.WithTimeout(context.Background(), lostRequestWait)
	defer cancel()
	answers := make(chan lostAnswer, 1)
	go func() {
		_, err := consumers.Info(ctx, session)
		answers <- lostAnswer{err: err, at: time.Now()}
	}()
	awaitRelaySent(t, relay, 1)
	awaitFlushedSinceDrop(t, relay)
	reconnected := cutAndAwaitReconnect(t, relay, conn)

	requireLostAtTheReconnect(t, "a consumer info", answers, reconnected.notYet)
}

// lostRelayedJetStream is a client's connection through relay, on the wall clock, whose JetStream
// requests and start wait to the test's give-up (answered), and the JetStream context a start is
// given on it, whose requests wait there too (testnats.MaxWait). A row of this file times a request
// lost with its connection on the wall clock, against the bound of its own context
// (lostRequestWait), so neither the client nor the context runs on a test's clock
// (relayedJetStream's rows do).
func lostRelayedJetStream(t *testing.T, relay *testnats.UnansweredRelay) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	client, err := Connect([]string{relay.URL()}, answered(t, WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect the client whose connection the read goes out on: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream through the relay: %v", err)
	}
	return client.Conn, js
}

// A KV read waited for through BoundedOn, the read a relay restart makes of the session's interest
// row (store.Registry.RefreshAt), fails with ErrRequestLostWithConnection at the reconnect when
// its connection is cut under it. nats.go sends the read on its shared response subscription and
// fails it only at its own MaxWait (10 s), and only ForceReconnect or a close clears that
// subscription's waiting requests, so a read sent into a socket that then died waited out its
// caller's whole deadline.
func TestAKeyValueReadLostWithItsConnectionFailsAtTheReconnect(t *testing.T) {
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
// ErrRequestLostWithConnection within lostRequestAfterReconnect of the reconnect while the
// client's `envoy nats reconnected` line is held in its logger's handler (heldReconnectLine).
// nats.go runs the reconnect's callback on the connection's one callback goroutine, so a line
// written there would hold the reconnect's report, and the connection watch the read waits under,
// for as long as the write waited on its sink, and the read would fail only at its deadline. The
// client hands the line to its connection's writer (callbackLines), which writes it on a goroutine
// of its own.
func TestALostRequestFailsAtTheReconnectWhileTheReconnectLineIsHeld(t *testing.T) {
	// Not parallel: the read must fail within 500 ms of the reconnect it times.
	const (
		bucket = "envoy_read_lost_under_held_line"
		key    = "ses_read_lost_under_held_line"
	)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+"."+key)
	h := &heldReconnectLine{entered: make(chan struct{}), release: make(chan struct{})}
	client, err := Connect([]string{relay.URL()}, answered(t, WithLogger(slog.New(h)), WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect the client whose connection the read goes out on: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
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
	testwait.Receive(t, "the client's envoy nats reconnected line to reach its held handler", h.entered)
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
// held until the row ends it (testnats.HandshakeHold.HoldReconnectUntilEnded, whose connect timeout
// runs to the test's give-up) and its ResendRefusedCore holds that client's lock meanwhile, and the
// read must answer within that handshake attempt: a read that waited for the lock would give no
// answer while the hold holds, and the wait for its answer fails the row at the give-up
// (AnswersWithinAttempt). No wall-clock bound decides the row, so it runs beside the package's
// other tests. It reads through a handle on a connection no client owns, for which the lookup reads
// every live client's copy, the held client's among them.
func TestAReadThroughBoundedOnWaitsForNoOtherClientsHeldHandshake(t *testing.T) {
	t.Parallel()
	const (
		bucket = "envoy_read_beside_held_handshake"
		key    = "ses_read_beside"
	)
	uri := testnats.URL(t)
	conn, js := setUpJetStream(t, uri)
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	if _, err := kv.Put(key, []byte("row")); err != nil {
		t.Fatalf("write the key the row reads: %v", err)
	}

	raw := testnats.Connect(t, uri)
	t.Cleanup(raw.Close)
	if clientOwning(raw) != nil {
		t.Fatal("the read's raw connection is owned by a client")
	}
	rawJS, err := raw.JetStream(nats.MaxWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open JetStream on the unowned connection: %v", err)
	}
	kv, err = OpenKeyValue(t.Context(), raw, rawJS, bucket)
	if err != nil {
		t.Fatalf("open the seeded bucket on the unowned connection: %v", err)
	}
	ctx := t.Context()

	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	lane, err := Connect([]string{hold.URL()}, answered(t, WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect the other client through the handshake hold: %v", err)
	}
	t.Cleanup(lane.Close)
	t.Cleanup(hold.Release)
	laneConn := lane.Connection()
	hold.HoldReconnectUntilEnded(t, laneConn)
	// The self-health probe's send, made while the lane reconnects, holds the lane's lock until the
	// held attempt ends; resent closes once it returns.
	resent := make(chan struct{})
	resending := make(chan uint64, 1)
	go func() {
		resending <- goroutinetest.ID()
		_ = lane.ResendRefusedCore()
		close(resent)
	}()
	// The other client's lock is held by its ResendRefusedCore once that call waits in nats.go's
	// status read (Conn.Status), which it makes under the lock and which waits for the held
	// handshake to let nats.go's connection lock go: its goroutine's stack and the lock's own state
	// say so, read at once.
	id := testwait.Receive(t, "the goroutine ID of the other client's ResendRefusedCore", resending)
	header := fmt.Sprintf("goroutine %d [", id)
	testwait.Until(t, "the other client's ResendRefusedCore to hold its lock, waiting in nats.go's status read under the held handshake", func() (string, bool) {
		select {
		case <-resent:
			t.Fatal("the other client's ResendRefusedCore returned during its held handshake: it did not hold its lock")
		default:
		}
		for _, trace := range goroutinetest.Traces() {
			if !strings.HasPrefix(trace, header) {
				continue
			}
			if !strings.Contains(trace, "(*Conn).Status(") {
				return trace, false
			}
			if lane.mu.TryLock() {
				lane.mu.Unlock()
				return "the client's lock free with ResendRefusedCore in nats.go's status read: " + trace, false
			}
			return trace, true
		}
		return "no trace for the ResendRefusedCore goroutine", false
	})

	answers := hold.AnswersWithinAttempt(t, laneConn, "a read through BoundedOn beside another client's held handshake", func() error {
		entry, answered, err := BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(key) })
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
// reads to (within), fails with ErrRequestLostWithConnection at the reconnect when its connection
// is cut under it once its watch is taken, rather than waiting out its bound: Dispatch's outbox
// makes two such reads to resolve a role's holder, and a hub link that drops under one cost the
// resolution that read's whole bound. The read is the one Buckets makes - a direct get of the
// role's claim on a handle opened on the client's connection - held to lostReadBound; the relay
// drops its request, and the cut comes once that request is out, by when the watch, which starts
// beside the call, has read the connection's reconnect count. The reconnect takes at most a
// quarter of the bound, and the read fails before half of it.
func TestARoleReadLostWithItsConnectionFailsAtTheReconnectNotAtItsBound(t *testing.T) {
	// Not parallel: the reconnect must come within 2 s, a quarter of lostReadBound.
	const role = "reviewer"
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.DIRECT.GET.KV_"+RoleClaimBucket+".$KV."+RoleClaimBucket+"."+role)
	client, err := Connect([]string{relay.URL()}, answered(t, WithReconnectWait(shortReconnectWait))...)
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

	// The read made again on the connection that came back is answered: it waits to the test's
	// give-up, not a bound of the row's own, since an answer can come late on a loaded machine.
	ctx := testwait.Context(t)
	if entry, answered, err := read(ctx); err != nil || !answered || entry.Revision() == 0 {
		t.Fatalf("the role read again after the reconnect = %v, answered %t; want the claim", err, answered)
	}
}

// A leader read waited for through BoundedOn fails with ErrRequestLostWithConnection at the
// reconnect when its connection is cut under it, rather than waiting out its bound. The
// listener's leader reads run so, internal/cistore's two aside, among them: the delete of a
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
// cistore's three, the reads of a CI record (Store.casState, Store.ClaimStillHeld and
// Store.storedAt), are not waited for through BoundedOn: casState and ClaimStillHeld pass
// context.Background, so RequestTimeout alone bounds each (GetFromLeader), and storedAt holds its
// read to recordWait (GetRevisionFromLeader); one whose request died with its connection waits all
// of its bound out. A leader read is a stream message get,
// `$JS.API.STREAM.MSG.GET.KV_<bucket>` (NewestFromLeader), whose answer nats.go waits for on its
// shared response subscription, and nats.go fails no request its connection drops, so a bare
// leader read whose request died with the old socket waits out its whole bound. The read is
// GetFromLeader of a role's claim on a handle opened on the client's connection, held to
// lostReadBound; the relay drops its request, and the cut comes once that request is out. The
// reconnect takes at most a quarter of the bound, and the read fails before half of it.
func TestALeaderReadLostWithItsConnectionFailsAtTheReconnectNotAtItsBound(t *testing.T) {
	// Not parallel: the reconnect must come within 2 s, a quarter of lostReadBound.
	const (
		role  = "reviewer"
		claim = `{"holder_session_id":"ses_leader_read_lost"}`
	)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.MSG.GET.KV_"+RoleClaimBucket)
	client, err := Connect([]string{relay.URL()}, answered(t, WithReconnectWait(shortReconnectWait))...)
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

	// The read made again on the connection that came back is answered: it waits to the test's
	// give-up, not a bound of the row's own, since an answer can come late on a loaded machine.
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
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	client, err := Connect([]string{relay.URL()}, answered(t, WithStreamSubjectsRefresh(time.Hour), WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	return relay, client
}

// A read of the takeover records (Client.TakeoverRecords) fails with ErrRequestLostWithConnection
// at the reconnect when its connection is cut under its STREAM.INFO, rather than waiting out its
// bound: the claim route's handover makes that read under the role's guard and within its 10-minute
// window (cmd/listener's runTakenRoleDrain), and nats.go fails no request its connection drops, so
// without the connection watch a read whose answer died with the old socket would hold the guard
// for that whole window. The relay drops the STREAM.INFO, and the cut comes once it is out. The
// reconnect takes at most a quarter of the read's bound, and the read fails before half of it.
func TestATakeoverRecordsReadLostWithItsConnectionFailsAtTheReconnectNotAtItsBound(t *testing.T) {
	// Not parallel: the reconnect must come within 2 s, a quarter of lostReadBound.
	relay, client := streamInfoThroughRelay(t)
	requireLostBeforeHalfItsBound(t, relay, client.Connection(), "a read of the takeover records", lostReadBound, func(ctx context.Context) error {
		_, err := client.TakeoverRecords(ctx, "")
		return err
	})

	// The read made again on the connection that came back is answered: it waits to the test's
	// give-up, not a bound of the row's own, since an answer can come late on a loaded machine.
	ctx := testwait.Context(t)
	if _, err := client.TakeoverRecords(ctx, ""); err != nil {
		t.Fatalf("the read of the takeover records again after the reconnect = %v, want an answer", err)
	}
}

// A read of a role's keep-time lanes (Client.KeptRoleForLaneSubjects) fails with
// ErrRequestLostWithConnection at the reconnect when its connection is cut under its STREAM.INFO,
// as the read of the takeover records above does. Without the connection bound, a read whose
// answer died with the old socket would hold the role's guard for roleKeepDrainWindow without
// walking any keep-time lane. The reconnect takes at most a quarter of the read's bound, and the
// read fails before half of it.
func TestAKeepTimeLanesReadLostWithItsConnectionFailsAtTheReconnectNotAtItsBound(t *testing.T) {
	// Not parallel: the reconnect must come within 2 s, a quarter of lostReadBound.
	relay, client := streamInfoThroughRelay(t)
	role := fmt.Sprintf("lost-keep-time-lanes-%d", time.Now().UnixNano())
	requireLostBeforeHalfItsBound(t, relay, client.Connection(), "a read of a role's keep-time lanes", lostReadBound, func(ctx context.Context) error {
		_, err := client.KeptRoleForLaneSubjects(ctx, role)
		return err
	})

	// The read made again on the connection that came back is answered: it waits to the test's
	// give-up, not a bound of the row's own, since an answer can come late on a loaded machine.
	ctx := testwait.Context(t)
	if _, err := client.KeptRoleForLaneSubjects(ctx, role); err != nil {
		t.Fatalf("the read of the keep-time lanes again after the reconnect = %v, want an answer", err)
	}
}

// A read of a kept copy (Client.NextStoredMessage on the kept role lanes), the read the listener's
// kept-role sweep walks the copies with (cmd/listener's walkKeptCopies), fails with
// ErrRequestLostWithConnection at the reconnect when its connection is cut before the answer
// comes, rather than waiting out its bound: the read goes through requestConfirmed, which waits
// for the reply under a watch of the connection it went out on, since nats.go fails no request
// whose connection drops. The relay drops the read's STREAM.MSG.GET but passes the flush behind
// it, so the publish is confirmed and the read is waiting on its reply when the link is cut, as
// the consumer call's row does: a cut before the flush's answer would fail the read on its own
// (nats.go closes a flush its connection drops), with no watch to show.
func TestAKeptCopyReadLostWithItsConnectionFailsAtTheReconnectNotAtItsBound(t *testing.T) {
	// Not parallel: the read must fail within 500 ms of the reconnect it times.
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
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
	client, err := Connect([]string{relay.URL()}, answered(t, WithStreamSubjectsRefresh(time.Hour), WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()

	relay.Arm(1)
	readCtx, cancelRead := context.WithTimeout(context.Background(), lostRequestWait)
	defer cancelRead()
	answers := make(chan lostAnswer, 1)
	go func() {
		_, err := client.NextStoredMessage(readCtx, subject, stored.Sequence)
		answers <- lostAnswer{err: err, at: time.Now()}
	}()
	awaitRelaySent(t, relay, 1)
	awaitFlushedSinceDrop(t, relay)
	reconnected := cutAndAwaitReconnect(t, relay, conn)

	requireLostAtTheReconnect(t, "a read of a kept copy", answers, reconnected.notYet)

	// The read made again on the connection that came back is answered with the copy: it waits to
	// the test's give-up, not a bound of the row's own, since an answer can come late on a loaded
	// machine.
	ctx := testwait.Context(t)
	read, err := client.NextStoredMessage(ctx, subject, stored.Sequence)
	if err != nil {
		t.Fatalf("the read of the kept copy again after the reconnect = %v, want an answer", err)
	}
	if read.Sequence != stored.Sequence {
		t.Fatalf("the read of the kept copy again after the reconnect answered sequence %d, want %d, the copy stored on %s", read.Sequence, stored.Sequence, subject)
	}
}

// reconnectAfterTheWatch is a link a row cuts through a proxy that refuses every dial while it is
// cut, so a watch reads the disconnect before any reconnect can come, and restores from the first
// watch that goes on past an event that left its request unlost (went, the client's
// WithWatchWentOn), which then waits for the reconnect's hooks (hook, the client's reconnect hook),
// or for the test's give-up or end (ended): those run after the client reported the reconnect's
// event (queueReconnect), so that watch goes on only once the event has come.
type reconnectAfterTheWatch struct {
	proxy       *testnats.Proxy
	armed       atomic.Bool
	restore     sync.Once
	heard       sync.Once
	reconnected chan struct{}
	// ended closes at the test's give-up or once the test has ended (testwait.Context).
	ended <-chan struct{}
	// at is when the reconnect's hooks ran, written before reconnected is closed.
	at time.Time
}

func newReconnectAfterTheWatch(t *testing.T, uri string) *reconnectAfterTheWatch {
	t.Helper()
	return &reconnectAfterTheWatch{proxy: testnats.StartProxy(t, uri), reconnected: make(chan struct{}), ended: testwait.Context(t).Done()}
}

func (r *reconnectAfterTheWatch) went() {
	if !r.armed.Load() {
		return
	}
	r.restore.Do(func() {
		r.proxy.Restore()
		select {
		case <-r.reconnected:
		case <-r.ended:
		}
	})
}

func (r *reconnectAfterTheWatch) hook(context.Context, *nats.Conn) error {
	if r.armed.Load() {
		r.heard.Do(func() {
			r.at = time.Now()
			close(r.reconnected)
		})
	}
	return nil
}

// cut cuts the link and returns when the reconnect's hooks have run: the link comes back only once
// a watch has gone on past the disconnect (went).
func (r *reconnectAfterTheWatch) cut(t *testing.T) time.Time {
	t.Helper()
	r.armed.Store(true)
	r.proxy.Cut()
	testwait.Receive(t, "the link to be restored and the reconnect's hooks to run: a watch to go on past the disconnect", r.reconnected)
	return r.at
}

// A request whose watch wakes at the disconnect and reads its connection unchanged, the reconnect
// not yet come, fails with ErrRequestLostWithConnection at that reconnect: after each event the
// watch takes the channel it waits on next before it reads the connection (connWatch.bound), so
// the reconnect's event, which closes the channel taken when it comes and none when none is taken
// (Client.connectionChangedLocked), closes the one the watch waits on. The request goes to a
// subscriber that never answers, and the reconnect lands just after the watch's read
// (reconnectAfterTheWatch).
//
// A watch that read the connection first and took its next channel after took it once the
// reconnect had reported its event to no channel, and waited on it for an event that had already
// come: the request waited out its whole deadline.
func TestARequestWhoseWatchReadTheDisconnectFailsAtTheReconnectThatFollows(t *testing.T) {
	// Not parallel: the request must fail within 500 ms of the reconnect it times.
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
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
	link := newReconnectAfterTheWatch(t, uri)
	client, err := Connect([]string{link.proxy.URL()}, answered(t, WithStreamSubjectsRefresh(time.Hour), WithWatchWentOn(link.went), WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	client.AddReconnectHook(link.hook)
	conn := client.Connection()

	ctx, cancel := context.WithTimeout(context.Background(), lostRequestWait)
	defer cancel()
	answers := make(chan lostAnswer, 1)
	go func() {
		_, err := RequestOnConnection(ctx, client, func(ctx context.Context) (*nats.Msg, error) {
			return conn.RequestWithContext(ctx, subject, nil)
		})
		answers <- lostAnswer{err: err, at: time.Now()}
	}()
	testwait.Receive(t, "the request to reach the subscriber that never answers", asked)
	reconnected := link.cut(t)

	requireLostAtTheReconnect(t, "a request to a subscriber that never answers", answers, reconnected)
}

// A pull whose watch wakes at the disconnect and reads its connection unchanged, the reconnect not
// yet come, ends with ErrSessionPullReconnected at that reconnect, rather than at the silence of
// twice its heartbeat: the pull's watch takes the channel it waits on next before it reads the
// connection (connWatch.lost), as a request's does (connWatch.bound), and the reconnect lands just
// after that read (reconnectAfterTheWatch).
//
// A watch that read the connection first and took its next channel after waited on a channel the
// reconnect had already passed by, and the pull went on waiting for a request the server had
// dropped with the old connection.
func TestAPullWhoseWatchReadTheDisconnectEndsAtTheReconnectThatFollows(t *testing.T) {
	// Not parallel: the pull must end within 500 ms of the reconnect it times.
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	link := newReconnectAfterTheWatch(t, uri)
	consumers, err := ConnectSessionConsumers([]string{link.proxy.URL()}, 0, nil, answered(t, WithWatchWentOn(link.went), WithReconnectWait(shortReconnectWait))...)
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

	ctx, cancel := context.WithTimeout(context.Background(), lostRequestWait)
	defer cancel()
	answers := make(chan lostAnswer, 1)
	go func() {
		_, err := pull.Next(ctx)
		answers <- lostAnswer{err: err, at: time.Now()}
	}()
	reconnected := link.cut(t)

	answer := testwait.Receive(t, "the pull whose connection was cut to answer", answers)
	if after := answer.at.Sub(reconnected); !errors.Is(answer.err, ErrSessionPullReconnected) || after > lostRequestAfterReconnect {
		t.Fatalf("the pull whose connection was cut under it answered %v, %s after the reconnect; want %v within %s of it",
			answer.err, after.Round(time.Millisecond), ErrSessionPullReconnected, lostRequestAfterReconnect)
	}
}

// A read made under a consumer lease must return its native reconnect refusal without admission
// or a resend, so the caller can release the lease before waiting for the connection.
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
	var native error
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
			info, err := client.JS().ConsumerInfo(Stream, durable, nats.Context(call))
			native = err
			return info, err
		})
		returned <- err
	}()
	err = testwait.Receive(t, "the no-admission read to refuse while its connection is still down", returned)
	if !errors.Is(err, ErrReconnecting) || err != native || errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the no-admission read answered %v, native %v; want the unchanged reconnect refusal, not an in-flight loss", err, native)
	}
	if ctx.Err() != nil || conn.Status() != nats.RECONNECTING {
		t.Fatalf("control: the caller ended (%v) or the connection returned (%s) before the read refused", ctx.Err(), conn.Status())
	}
	if got := client.reconnectWaits.Load(); got != waited {
		t.Fatalf("the no-admission read entered the reconnect wait: count %d, was %d", got, waited)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("the no-admission read invoked its request %d times, want one native refusal", got)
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
	client, err := Connect([]string{relay.URL()}, answered(t, WithReconnectWait(shortReconnectWait), WithStreamSubjectsRefresh(time.Hour),
		withBeforeRequestSend(func() {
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
