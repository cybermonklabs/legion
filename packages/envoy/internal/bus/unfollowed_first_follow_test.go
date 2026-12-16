package bus

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows of this file make a generic watched call on a connection nothing follows yet, so the
// call is the connection's first follow. Following a connection registers nats.go's status
// listener (lifeOf), and that registration waits for nats.go's connection lock. A socket write that
// takes no byte holds that lock for as long as it stalls (testnats.HoldStalledWrite), up to nats.go's
// own write deadline (FlusherTimeout, a minute), which then fails the write. Each row requires the
// call itself to start while the write stalls and nothing follows the connection: the follow runs
// beside the call (the terminal worker earlyWatchOf starts; on main, the watch beside the call),
// never on the caller's goroutine before it. Each passes on main. A first follow made inline before
// the call (the inline first-follow mutant: earlyWatchOf calls lifeOf on the caller's goroutine,
// with no terminal worker) holds the call behind the stalled write, so the call starts only after
// that follow, once the write deadline has let the lock go, and each row fails there.
// cmd/dispatch's unfollowed_leased_pass_test.go is the third such row, C4's.

// unfollowedClient is a heldHandshakeClient whose keeper and periodic read of the deployed
// subjects are an hour away, so neither sends a watched request on its connection while the row
// runs: each would follow that connection. The constructor's own stream ensure sends its requests
// unwatched. The row reads that nothing follows the connection (unfollowedRequire) before it relies
// on it.
func unfollowedClient(t *testing.T, options ...ConnectOption) (*Client, *testnats.HandshakeHold) {
	t.Helper()
	return heldHandshakeClient(t, append([]ConnectOption{WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour)}, options...)...)
}

// unfollowedBucket creates the bucket config names on a connection of its own to the package's
// shared server, deleted at the test's end, and returns nats.go's handle of it on that connection.
// Nothing of it goes on a client's connection.
func unfollowedBucket(t *testing.T, config *nats.KeyValueConfig) nats.KeyValue {
	t.Helper()
	setup := testnats.Connect(t, testnats.URL(t))
	js, err := setup.JetStream()
	if err != nil {
		t.Fatalf("open JetStream on the setup connection: %v", err)
	}
	kv, err := js.CreateKeyValue(config)
	if err != nil {
		t.Fatalf("create bucket %s: %v", config.Bucket, err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(config.Bucket) })
	return kv
}

// unfollowedHandle is a KeyValue of bucket on client's connection built around raw handles
// (NewKeyValue): nats.go's legacy lookup of the bucket and its jetstream handle of it, each one
// request of nats.go's own, which no watch of the bus follows. A handle opened through the bus
// (OpenKeyValue, WrapKeyValue, EnsureKeyValue) sends its open as a watched call, which would follow
// the connection.
func unfollowedHandle(t *testing.T, client *Client, bucket string) KeyValue {
	t.Helper()
	conn := client.Connection()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open nats.go's JetStream on the client's connection: %v", err)
	}
	legacy, err := js.KeyValue(bucket)
	if err != nil {
		t.Fatalf("look bucket %s up through nats.go: %v", bucket, err)
	}
	streams, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open nats.go's jetstream API on the client's connection: %v", err)
	}
	watch, err := streams.KeyValue(testwait.Context(t), bucket)
	if err != nil {
		t.Fatalf("open the jetstream handle of bucket %s: %v", bucket, err)
	}
	kv := NewKeyValue(legacy, watch, streams)
	if kv.owner != client {
		t.Fatalf("the handle names %p as its connection's owner, want the client %p", kv.owner, client)
	}
	return kv
}

// unfollowedRequire fails t unless nothing follows conn (UnfollowedForTest); when names the moment
// of the reading.
func unfollowedRequire(t *testing.T, conn *nats.Conn, when string) {
	t.Helper()
	if !UnfollowedForTest(conn) {
		t.Fatalf("the connection is followed %s: the row needs a connection nothing follows, so that its call is the connection's first follow", when)
	}
}

// unfollowedTracesWith is every trace among traces, one dump of every goroutine
// (goroutinetest.Traces), that names frame: what a wait for a call reads while the call has not
// reached the point the wait asks for, so the wait's failure shows where the call is.
func unfollowedTracesWith(traces []string, frame string) string {
	var with []string
	for _, trace := range traces {
		if strings.Contains(trace, frame) {
			with = append(with, trace)
		}
	}
	if len(with) == 0 {
		return "no goroutine names " + frame
	}
	return strings.Join(with, "\n\n")
}

// unfollowedOwnTrace is the trace of the calling goroutine, its "created by" line included.
func unfollowedOwnTrace() string {
	buf := make([]byte, 16<<10)
	for {
		n := runtime.Stack(buf, false)
		if n < len(buf) {
			return string(buf[:n])
		}
		buf = make([]byte, 2*len(buf))
	}
}

// R4-1, C3 on a connection nothing follows. The KeyValue size diagnostic of a write past its
// bucket's largest value (KeyValue.tooLarge) reads the bucket's limit from its stream, a watched
// call (watchedOn) on the handle's connection, under RequestTimeout on the client's clock. Here
// that call is the connection's first follow, made while a socket write that takes no byte holds
// nats.go's connection lock. The call must start at once: its STREAM.INFO reaches nats.go's lock
// (useOldRequestStyle) on the call's own goroutine while nothing follows the connection, and the
// diagnostic answers within a second of the fake clock reaching RequestTimeout, the lock still
// held, as TestAKeyValueSizeDiagnosticDoesNotWaitForAStalledWrite requires of a followed
// connection.
//
// The handle is built around raw handles (unfollowedHandle) and the bucket's refusal is taken on
// a connection of the row's own (unfollowedBucket), so the client's connection makes no watched
// call before the diagnostic's. Nothing follows the connection once the handle is built, once the
// write stalls, and while the diagnostic's request waits at the lock: the diagnostic's own follow
// waits behind the write, beside its call.
//
// It passes on main, and the inline first-follow mutant fails it. There the diagnostic's goroutine
// follows the connection (lifeOf) before its call, and that follow waits for the stalled write
// until nats.go's write deadline (FlusherTimeout, a minute) fails the write and lets the lock go.
// The row then fails at the first of: the diagnostic answering before its request was seen at
// nats.go's lock, the request reaching the lock with the connection already followed, or the wait
// for the request at the lock giving up with the diagnostic's goroutine in that follow.
func TestAKeyValueSizeDiagnosticOnAConnectionNothingFollowsDoesNotWaitForAStalledWrite(t *testing.T) {
	// Not parallel: the diagnostic must answer within 1 s on the wall clock once its wait is over.
	testnats.RequireSocketQueues(t)
	start := time.Now()
	fake := clocktest.New(start)
	client, hold := unfollowedClient(t, WithClock(fake))
	conn := client.Connection()
	const bucket, key, valueBound = "kv_unfollowed_size", "large", 4096
	setup := unfollowedBucket(t, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, MaxValueSize: valueBound})
	const valueSize = valueBound + 1
	_, refusal := setup.Put(key, make([]byte, valueSize))
	var apiErr *nats.APIError
	if !errors.As(refusal, &apiErr) || apiErr.ErrorCode != jsStreamMessageExceedsMaximum {
		t.Fatalf("KV write past the bucket limit returned %v, want the stream's size refusal", refusal)
	}
	kv := unfollowedHandle(t, client, bucket)
	unfollowedRequire(t, conn, "once the handle is built")
	hold.HoldStalledWrite(t, conn)
	if t.Failed() {
		return
	}
	unfollowedRequire(t, conn, "once the write stalls")

	formatted := make(chan error, 1)
	go func() { formatted <- kv.tooLarge(key, valueSize, refusal) }()
	// Wait for the real STREAM.INFO send to reach nats.go's lock, after it checked its context.
	// Moving the clock earlier could make the send return on its own.
	trace := testwait.Until(t, "the bucket-size read on a connection nothing follows to start its STREAM.INFO, which waits at nats.go's connection lock (useOldRequestStyle) behind the stalled write", func() (string, bool) {
		select {
		case got := <-formatted:
			t.Fatalf("the bucket-size diagnostic answered %v before its STREAM.INFO was seen waiting at nats.go's lock behind the stalled write: its call did not start while the write stalled", got)
		default:
		}
		traces := goroutinetest.Traces()
		for _, trace := range traces {
			if strings.Contains(trace, "KeyValue.tooLarge") && strings.Contains(trace, "(*Conn).useOldRequestStyle(") {
				return trace, true
			}
		}
		return unfollowedTracesWith(traces, "KeyValue.tooLarge"), false
	})
	// Read after the request was seen at the lock: a follow made before the call is in place by then,
	// and one made beside it still waits behind the write.
	if !UnfollowedForTest(conn) {
		t.Fatalf("the connection was already followed once the diagnostic's STREAM.INFO reached nats.go's lock: the diagnostic followed it before its call, and the call waited for that follow behind the stalled write:\n%s", trace)
	}
	t.Logf("the diagnostic's request waits at nats.go's lock on a connection nothing follows:\n%s", trace)
	end := start.Add(RequestTimeout)
	standJustBefore(t, fake, end, "the bucket-size read's RequestTimeout")
	requireNothingYet(t, formatted, "the bucket-size diagnostic")
	fake.Set(end)
	got := testnats.AnswersWithin(t, time.Second, "the bucket-size diagnostic at RequestTimeout", func() error {
		return <-formatted
	})[0]
	testnats.RequireLockHeld(t, conn)
	want := fmt.Sprintf("%v: a value of %d bytes for key %q past the largest value of bucket %s: %v",
		ErrTooLarge, valueSize, key, bucket, refusal)
	if !errors.Is(got, ErrTooLarge) || !errors.Is(got, refusal) || got.Error() != want {
		t.Fatalf("diagnostic returned %v, want %q wrapping ErrTooLarge and the stream's refusal", got, want)
	}
}

// R4-3, C12 on a connection nothing follows. A watcher's stop (KeyWatcher.Stop) is a watched call
// (watchedOn) whose call unsubscribes the watch, which takes nats.go's connection lock. Here the
// watch is made through a handle built around raw handles (unfollowedHandle), whose WatchKeys
// sends its consumer create as nats.go's own request, so the stop is the connection's first
// follow, made while a socket write that takes no byte holds that lock. The stop must still enter
// its watched call: the watch beside its call begins (the besideWatchBegins seam, on a goroutine
// the stop's own boundedBeside started) while the write stalls and nothing follows the connection,
// and the stop does not answer before the release. Once the row releases the write, the stop
// unsubscribes: it answers nil and the watcher's updates close.
//
// It passes on main, and the inline first-follow mutant fails it. There the stop follows the
// connection (lifeOf) on its own goroutine before its boundedBeside, and that follow waits for the
// stalled write until nats.go's write deadline (FlusherTimeout, a minute) fails the write. The
// seam then runs only after the follow, which it reads, and the row fails on that; were the write
// to stall past the row's own wait, the wait for the stop's own entry would give up instead.
func TestAWatchersStopOnARawHandleOfAConnectionNothingFollowsEntersItsCallWhileAWriteStalls(t *testing.T) {
	t.Parallel()
	testnats.RequireSocketQueues(t)
	client, hold := unfollowedClient(t)
	conn := client.Connection()
	const bucket = "kv_unfollowed_stop"
	unfollowedBucket(t, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	kv := unfollowedHandle(t, client, bucket)
	// The watcher lives until its stop: its context has no deadline, and the test's end cancels it.
	watchCtx, endWatch := context.WithCancel(context.Background())
	t.Cleanup(endWatch)
	watcher, err := kv.WatchKeys(watchCtx, jetstream.AllKeys)
	if err != nil {
		t.Fatalf("watch the bucket's keys: %v", err)
	}
	delivered, updatesClosed := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(updatesClosed)
		first := true
		for entry := range watcher.Updates() {
			if entry == nil && first {
				first = false
				close(delivered)
			}
		}
	}()
	testwait.Receive(t, "the watch's first delivery of the empty bucket", delivered)
	unfollowedRequire(t, conn, "once the watch has delivered")
	release := hold.HoldStalledWrite(t, conn)
	if t.Failed() {
		return
	}
	unfollowedRequire(t, conn, "once the write stalls")

	// The seam reports only the watch whose goroutine the stop's own boundedBeside started (its
	// trace's "created by" line names boundedBeside and the stop's goroutine), with whether the
	// connection was already followed as that watch began.
	type unfollowedEntry struct {
		trace    string
		followed bool
	}
	var stopper atomic.Uint64
	entered := make(chan unfollowedEntry, 1)
	begins := func() {
		own := unfollowedOwnTrace()
		if strings.Contains(own, fmt.Sprintf("internal/bus.boundedBeside[...] in goroutine %d\n", stopper.Load())) {
			select {
			case entered <- unfollowedEntry{trace: own, followed: !UnfollowedForTest(conn)}:
			default:
			}
		}
	}
	client.besideWatchBegins.Store(&begins)
	t.Cleanup(func() { client.besideWatchBegins.Store(nil) })
	stopped := make(chan error, 1)
	go func() {
		stopper.Store(goroutinetest.ID())
		stopped <- watcher.Stop()
	}()
	entry := testwait.Receive(t, "the stop's own entry: KeyWatcher.Stop on a connection nothing follows to begin the watch beside its unsubscribe while the write stalls", entered)
	if entry.followed {
		t.Fatalf("the stop's watched call began only once the connection was followed: the stop followed it before its call, and the call waited for that follow behind the stalled write:\n%s", entry.trace)
	}
	unfollowedRequire(t, conn, "while the stop's call waits behind the stalled write")
	testnats.RequireLockHeld(t, conn)
	t.Logf("the stop entered its watched call on a connection nothing follows:\n%s", entry.trace)
	select {
	case err := <-stopped:
		t.Fatalf("the stop answered %v with the write still stalled, want no answer before its unsubscribe can take nats.go's lock", err)
	case <-updatesClosed:
		t.Fatal("the watcher's updates closed with the write still stalled, before the stop could unsubscribe")
	default:
	}
	release()
	if err := testwait.Receive(t, "the stop's answer once the write is released", stopped); err != nil {
		t.Fatalf("the stop answered %v once the write was released, want nil", err)
	}
	testwait.Receive(t, "the watcher's updates to close once the stop has unsubscribed", updatesClosed)
}
