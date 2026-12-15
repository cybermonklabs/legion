package bus

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"strconv"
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

// lostRequestAfterReconnect bounds how long after the reconnect a request lost with its
// connection may take to fail: the client's connection event and one check of the connection,
// with room for a loaded test machine, and far inside lostRequestWait.
const lostRequestAfterReconnect = 500 * time.Millisecond

// awaitRelaySent waits until relay has counted want sends of its subject since it was armed.
func awaitRelaySent(t *testing.T, relay *testnats.UnansweredRelay, want int) {
	t.Helper()
	deadline := time.Now().Add(lostRequestWait)
	for relay.Sent() < want {
		if time.Now().After(deadline) {
			t.Fatalf("the relay counted %d sends of %s, want %d", relay.Sent(), relay.Subject(), want)
		}
		time.Sleep(time.Millisecond)
	}
}

// awaitFlushedSinceDrop waits until the server's answer to the flush behind the request relay
// dropped is in the client's socket (testnats.UnansweredRelay.FlushedSinceDrop), so a cut made
// after it finds the publish confirmed and the call waiting on its reply rather than on its flush,
// which nats.go would fail at the cut on its own.
func awaitFlushedSinceDrop(t *testing.T, relay *testnats.UnansweredRelay) {
	t.Helper()
	deadline := time.Now().Add(lostRequestWait)
	for !relay.FlushedSinceDrop() {
		if time.Now().After(deadline) {
			t.Fatalf("the server did not answer the flush behind the dropped %s within %s", relay.Subject(), lostRequestWait)
		}
		time.Sleep(time.Millisecond)
	}
}

// lostAnswer is what a call whose request a row lost answered, and when.
type lostAnswer struct {
	err error
	at  time.Time
}

// cutAndAwaitReconnect cuts every link of relay once its dropped request is out, and returns when
// conn has reconnected through it.
func cutAndAwaitReconnect(t *testing.T, relay *testnats.UnansweredRelay, conn *nats.Conn) time.Time {
	t.Helper()
	before := conn.Stats().Reconnects
	relay.Drop()
	deadline := time.Now().Add(lostRequestWait)
	for conn.Stats().Reconnects == before {
		if time.Now().After(deadline) {
			t.Fatalf("the connection did not reconnect through the relay within %s", lostRequestWait)
		}
		time.Sleep(time.Millisecond)
	}
	return time.Now()
}

// requireLostAtTheReconnect requires the call to have answered ErrRequestLostWithConnection
// within lostRequestAfterReconnect of the reconnect.
func requireLostAtTheReconnect(t *testing.T, what string, answers <-chan lostAnswer, reconnected time.Time) {
	t.Helper()
	var answer lostAnswer
	select {
	case answer = <-answers:
	case <-time.After(lostRequestWait + time.Second):
		t.Fatalf("%s whose connection was cut has not answered %s after the reconnect", what, lostRequestWait+time.Second)
	}
	after := answer.at.Sub(reconnected)
	if !errors.Is(answer.err, ErrRequestLostWithConnection) || after > lostRequestAfterReconnect {
		t.Fatalf("%s whose connection was cut under it answered %v, %s after the reconnect; want %v within %s of it, not the %s deadline",
			what, answer.err, after.Round(time.Millisecond), ErrRequestLostWithConnection, lostRequestAfterReconnect, lostRequestWait)
	}
}

// loseWithTheConnection arms relay to drop the next send of its subject, makes call within bound on
// conn's client, and cuts relay's links once that send is out: the order of a request whose bytes
// reached the socket and then died with it. It returns when call began, when conn reconnected, and
// where call's answer comes.
func loseWithTheConnection(t *testing.T, relay *testnats.UnansweredRelay, conn *nats.Conn, bound time.Duration, call func(context.Context) error) (began, reconnected time.Time, answers <-chan lostAnswer) {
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
	requireLostAtTheReconnect(t, what, answers, reconnected)
}

// lostReadBound is the bound the reads requireLostBeforeHalfItsBound loses are held to: well above
// the reconnect the row cuts its connection into (nats.go dials the same server again after its
// ReconnectWait, 1 s), which the row requires to take at most a quarter of it, so a read that fails
// before half of it failed at the reconnect and not at its bound. roles.Buckets holds its reads to
// 2 s (readTimeout), which leaves no such margin over that second; the takeover records are read
// within their caller's context, the claim route's handover window of 10 minutes among them.
const lostReadBound = 8 * time.Second

// requireLostBeforeHalfItsBound makes call within bound on conn's client, loses its request with
// the connection (loseWithTheConnection), and requires the reconnect to come within a quarter of
// bound from call's start and call to answer ErrRequestLostWithConnection before half of it: a call
// that fails that soon failed at the reconnect, and one that waited for its bound fails the row.
func requireLostBeforeHalfItsBound(t *testing.T, relay *testnats.UnansweredRelay, conn *nats.Conn, what string, bound time.Duration, call func(context.Context) error) {
	t.Helper()
	began, reconnected, answers := loseWithTheConnection(t, relay, conn, bound, call)
	if took := reconnected.Sub(began); took > bound/4 {
		t.Fatalf("the connection reconnected %s after %s began, past a quarter of its %s bound: the row cannot tell a call that failed at the reconnect from one that failed at its bound",
			took.Round(time.Millisecond), what, bound)
	}
	var answer lostAnswer
	select {
	case answer = <-answers:
	case <-time.After(bound + time.Second):
		t.Fatalf("%s whose connection was cut has not answered %s after it began", what, bound+time.Second)
	}
	if took := answer.at.Sub(began); !errors.Is(answer.err, ErrRequestLostWithConnection) || took >= bound/2 {
		t.Fatalf("%s whose connection was cut under it answered %v, %s after it began and %s after the reconnect; want %v before half its %s bound",
			what, answer.err, took.Round(time.Millisecond), answer.at.Sub(reconnected).Round(time.Millisecond), ErrRequestLostWithConnection, bound)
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

	requireLostAtTheReconnect(t, "a consumer info", answers, reconnected)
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
	select {
	case <-h.entered:
	case <-time.After(lostRequestWait):
		t.Fatalf("the client wrote no envoy nats reconnected line within %s of the read's failure", lostRequestWait)
	}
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
	// The other client's lock is held by its ResendRefusedCore once it stays taken across two
	// looks 50 ms apart: every other hold of it lasts microseconds.
	deadline := time.Now().Add(lostRequestWait)
	for taken := 0; taken < 2; time.Sleep(50 * time.Millisecond) {
		select {
		case <-resent:
			t.Fatal("the other client's ResendRefusedCore returned during its held handshake: it did not hold its lock")
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the other client's ResendRefusedCore did not hold its lock within %s of its held handshake", lostRequestWait)
		}
		if !lane.mu.TryLock() {
			taken++
			continue
		}
		lane.mu.Unlock()
		taken = 0
	}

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
	ctx, cancel := context.WithTimeout(context.Background(), lostReadBound)
	defer cancel()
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
	ctx, cancel := context.WithTimeout(context.Background(), lostReadBound)
	defer cancel()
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

	// The read made again on the connection that came back is answered.
	ctx, cancel := context.WithTimeout(context.Background(), lostReadBound)
	defer cancel()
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

	// The read made again on the connection that came back is answered.
	ctx, cancel := context.WithTimeout(context.Background(), lostReadBound)
	defer cancel()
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

	requireLostAtTheReconnect(t, "a read of a kept copy", answers, reconnected)

	// The read made again on the connection that came back is answered with the copy.
	ctx, cancel := context.WithTimeout(context.Background(), lostRequestWait)
	defer cancel()
	read, err := client.NextStoredMessage(ctx, subject, stored.Sequence)
	if err != nil {
		t.Fatalf("the read of the kept copy again after the reconnect = %v, want an answer", err)
	}
	if read.Sequence != stored.Sequence {
		t.Fatalf("the read of the kept copy again after the reconnect answered sequence %d, want %d, the copy stored on %s", read.Sequence, stored.Sequence, subject)
	}
}

// A confirmed lane read whose reply is lost with its connection is not a flush failure. The
// reply-wait hook fires only after the request's publish and flush completed, and its connection
// watch is installed. The relay drops the lane request but forwards the confirming PING and PONG.
func TestAConfirmedLaneReadLosesItsReplyAtTheReconnect(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect stream owner: %v", err)
	}
	t.Cleanup(owner.Close)
	subject := KeptRoleSubject("confirmed-lane-read")
	if _, err := owner.JS().Publish(subject, []byte(`{"copy":1}`)); err != nil {
		t.Fatalf("store a kept copy: %v", err)
	}
	relay := testnats.StartUnansweredRelayOn(t, uri, storedMessageAPI)
	client, err := Connect([]string{relay.URL()}, WithPromptReconnect(), WithStreamSubjectsRefresh(time.Hour),
		WithSilentCutDetection(), WithSilentCutPingInterval(time.Duration(1<<63-1)))
	if err != nil {
		t.Fatalf("connect through unanswered relay: %v", err)
	}
	t.Cleanup(client.Close)
	// With the relay unarmed, the same read is answered; the test does not depend on an empty
	// stream or a missing responder to produce the lost-reply result.
	if _, err := client.LastStoredMessage(testwait.Context(t), subject); err != nil {
		t.Fatalf("control: read the kept lane with the relay unarmed: %v", err)
	}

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
	conn := client.Connection()
	before := conn.Stats().Reconnects
	answers := make(chan error, 1)
	readCtx := testwait.Context(t)
	go func() {
		_, err := client.LastStoredMessage(readCtx, subject)
		answers <- err
	}()
	testwait.Receive(t, "the lane read to enter its connection-watched reply wait", waiting)
	if err := readCtx.Err(); err != nil || conn.Status() != nats.CONNECTED || conn.Stats().Reconnects != before {
		t.Fatalf("the read entered reply wait with context %v, connection %v and %d reconnects; want a live context and the unchanged connection", err, conn.Status(), conn.Stats().Reconnects)
	}
	testwait.Eventually(t, "the relay to record the confirming PONG", relay.FlushedSinceDrop)
	if sent := relay.Sent(); sent != 1 {
		t.Fatalf("at reply-wait entry the relay counted %d dropped requests; want exactly one", sent)
	}
	select {
	case err := <-answers:
		t.Fatalf("the dropped read answered before the cut: %v", err)
	default:
	}
	relay.Drop()
	testwait.Eventually(t, "the lane reader's connection to reconnect", func() bool {
		return conn.Status() == nats.CONNECTED && conn.Stats().Reconnects > before
	})
	if err := testwait.Receive(t, "the read whose confirmed request lost its reply to return", answers); !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the read whose confirmed request lost its reply answered %v; want %v", err, ErrRequestLostWithConnection)
	}
	if sent := relay.Sent(); sent != 1 {
		t.Fatalf("the read sent %d requests after reconnect; want exactly one", sent)
	}
}

// reconnectAfterTheWatch is a link a row cuts through a proxy that refuses every dial while it is
// cut, so a watch reads the disconnect before any reconnect can come, and restores from the first
// watch that goes on past an event that left its request unlost (went, the client's
// WithWatchWentOn), which then waits for the reconnect's hooks (hook, the client's reconnect hook):
// those run after the client reported the reconnect's event (queueReconnect), so that watch goes
// on only once the event has come.
type reconnectAfterTheWatch struct {
	proxy       *testnats.Proxy
	armed       atomic.Bool
	restore     sync.Once
	heard       sync.Once
	reconnected chan struct{}
	// at is when the reconnect's hooks ran, written before reconnected is closed.
	at time.Time
}

func newReconnectAfterTheWatch(t *testing.T, uri string) *reconnectAfterTheWatch {
	t.Helper()
	return &reconnectAfterTheWatch{proxy: testnats.StartProxy(t, uri), reconnected: make(chan struct{})}
}

func (r *reconnectAfterTheWatch) went() {
	if !r.armed.Load() {
		return
	}
	r.restore.Do(func() {
		r.proxy.Restore()
		select {
		case <-r.reconnected:
		case <-time.After(lostRequestWait):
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
	select {
	case <-r.reconnected:
		return r.at
	case <-time.After(2 * lostRequestWait):
		t.Fatalf("the link was not restored within %s of the cut: no watch went on past the disconnect", 2*lostRequestWait)
		return time.Time{}
	}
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
	if err := silent.Flush(); err != nil {
		t.Fatalf("flush the subscriber that never answers: %v", err)
	}
	link := newReconnectAfterTheWatch(t, uri)
	client, err := Connect([]string{link.proxy.URL()}, WithStreamSubjectsRefresh(time.Hour), WithWatchWentOn(link.went))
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
	select {
	case <-asked:
	case <-time.After(lostRequestWait):
		t.Fatalf("the request never reached the subscriber that never answers")
	}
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
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	link := newReconnectAfterTheWatch(t, uri)
	consumers, err := ConnectSessionConsumers([]string{link.proxy.URL()}, 0, nil, WithWatchWentOn(link.went))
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

	var answer lostAnswer
	select {
	case answer = <-answers:
	case <-time.After(lostRequestWait + time.Second):
		t.Fatalf("the pull whose connection was cut has not answered %s after the reconnect", lostRequestWait+time.Second)
	}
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
	client, err := Connect([]string{relay.URL()}, answered(t, WithStreamSubjectsRefresh(time.Hour),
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
type heldFlushRelay struct {
	url      string
	subject  string
	armed    atomic.Bool
	forward  atomic.Bool
	sends    atomic.Int64
	pending  chan heldFlushLink
	stop     chan struct{}
	stopOnce sync.Once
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
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	reader := bufio.NewReader(client)
	dropped := false
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		var payload []byte
		if len(fields) >= 3 && (fields[0] == "PUB" || fields[0] == "HPUB") {
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil {
				return
			}
			payload = make([]byte, size+2)
			if _, err := io.ReadFull(reader, payload); err != nil {
				return
			}
			if r.armed.Load() && fields[1] == r.subject {
				if r.sends.Add(1) == 1 {
					dropped = true
					if !r.forward.Load() {
						continue
					}
				}
			}
		}
		if dropped && strings.TrimSpace(line) == "PING" {
			select {
			case r.pending <- heldFlushLink{client: client, server: server}:
			case <-r.stop:
				return
			}
			<-r.stop
			return
		}
		if _, err := io.WriteString(server, line); err != nil {
			return
		}
		if len(payload) != 0 {
			if _, err := server.Write(payload); err != nil {
				return
			}
		}
	}
}

// A stored read and a core request both use a confirming flush. A reconnectable cut during that
// flush must be named from the connection's recorded life, while explicit close and cancellation
// retain their own errors.
func TestAStoredReadNamesAnInterruptedFlushAfterItsConnectionReconnected(t *testing.T) {
	t.Parallel()
	interruptedFlushCases(t, false)
}

func TestACoreRequestNamesAnInterruptedFlushAfterItsConnectionReconnected(t *testing.T) {
	t.Parallel()
	interruptedFlushCases(t, true)
}

func interruptedFlushCases(t *testing.T, core bool) {
	t.Helper()
	for _, mode := range []string{"reconnect", "queued reply before reconnect", "explicit close", "caller cancellation"} {
		t.Run(mode, func(t *testing.T) {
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
			const replyData = "held-flush-answer"
			if mode == "queued reply before reconnect" {
				if core {
					_, err = owner.Connection().Subscribe(subject, func(msg *nats.Msg) {
						_ = msg.Respond([]byte(replyData))
					})
					if err != nil {
						t.Fatalf("subscribe the core responder: %v", err)
					}
					if err := owner.Connection().FlushWithContext(testwait.Context(t)); err != nil {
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
			incomingBefore := conn.Stats().InMsgs
			subscriptionsBefore := conn.NumSubscriptions()
			connected := conn.StatusChanged(nats.CONNECTED)
			defer conn.RemoveStatusListener(connected)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			relay.forward.Store(mode == "queued reply before reconnect")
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
			link := testwait.Receive(t, "the stored read's pending PING", relay.pending)
			if mode == "queued reply before reconnect" {
				if subscriptions := conn.NumSubscriptions(); subscriptions != subscriptionsBefore+1 {
					t.Fatalf("the request connection has %d subscriptions, want exactly one more than its initial %d", subscriptions, subscriptionsBefore)
				}
				// The reply is the only message this connection can receive. Its read loop must
				// finish enqueueing it before it processes EOF and reconnects after the cut.
				testwait.Eventually(t, "the response to reach the request connection", func() bool {
					return conn.Stats().InMsgs > incomingBefore
				})
			}
			switch mode {
			case "reconnect", "queued reply before reconnect":
				_ = link.client.Close()
				_ = link.server.Close()
			case "explicit close":
				conn.Close()
			case "caller cancellation":
				cancel()
			}
			testwait.Receive(t, "the interrupted flush to return", gate.entered)
			if mode == "reconnect" || mode == "queued reply before reconnect" {
				testwait.Receive(t, "the same connection to reconnect", connected)
				if client.Connection() != conn || conn.Stats().Reconnects <= before {
					t.Fatal("the original connection did not reconnect in place")
				}
			}
			gate.unblock()
			got := testwait.Receive(t, "the request to return", answers)
			err = got.err
			switch mode {
			case "reconnect":
				if !errors.Is(err, nats.ErrConnectionClosed) || !errors.Is(err, ErrRequestLostWithConnection) {
					t.Fatalf("interrupted flush after reconnect = %v; want ErrRequestLostWithConnection retaining nats.ErrConnectionClosed", err)
				}
				if err := conn.FlushTimeout(lostRequestWait); err != nil {
					t.Fatalf("flush the reconnected link: %v", err)
				}
			case "queued reply before reconnect":
				if err != nil || got.data != replyData {
					t.Fatalf("interrupted flush with a queued reply = %q, %v; want %q without error", got.data, err, replyData)
				}
			case "explicit close":
				if !errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) {
					t.Fatalf("flush on explicitly closed connection = %v; want nats.ErrConnectionClosed without a reconnect or lost-request classification", err)
				}
			case "caller cancellation":
				if !errors.Is(err, context.Canceled) || errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) || errors.Is(err, nats.ErrConnectionClosed) {
					t.Fatalf("cancelled flush = %v; want context.Canceled without a connection error", err)
				}
			}
			if got := relay.sends.Load(); got != 1 {
				t.Fatalf("stored read sent %d requests; want exactly one, since it may have been sent", got)
			}
		})
	}
}

// A permission denial on the same request path is not a connection loss.
func TestAStoredReadDeniedByTheServerIsNotAConnectionLoss(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	server := testnats.StartNkeyGranted(t, public, "_INBOX.>")
	client, err := Connect([]string{server.URL}, WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect the granted client: %v", err)
	}
	t.Cleanup(client.Close)
	_, err = client.LastStoredMessage(testwait.Context(t), KeptRoleSubject("denied-read"))
	if !errors.Is(err, ErrPublishDenied) || !errors.Is(err, nats.ErrPermissionViolation) ||
		errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("denied stored read = %v; want permission denial, not a connection error", err)
	}
}
