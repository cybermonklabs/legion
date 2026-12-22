package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A client that asked for stream message reads (WithStreamMessageReads) reads and creates keys of
// an AllowDirect bucket without one direct get: Get, GetRevision, a Get of a key it does not hold
// and of a deleted one, and Create over a delete marker and over a live value all go through the
// stream message get, read off the wire from a second connection, and answer what nats.go's own
// reads answer. The control in the same row is a client that did not ask, whose Get of the same
// key is a direct get, so the wire reading sees one when it is sent.
func TestAClientWithStreamMessageReadsReadsAndCreatesWithNoDirectGet(t *testing.T) {
	t.Parallel()
	const bucket = "kv_message_reads"
	const key = "ses_live"
	stream := "KV_" + bucket
	uri := testnats.URL(t)
	client, err := Connect([]string{uri}, answered(t, WithStreamMessageReads())...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := EnsureKeyValue(testwait.Context(t), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create bucket %s: %v", bucket, err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	watcher, err := Connect([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the second connection: %v", err)
	}
	t.Cleanup(watcher.Close)
	directGets, err := watcher.Conn.SubscribeSync("$JS.API.DIRECT.GET.>")
	if err != nil {
		t.Fatalf("subscribe to the direct gets: %v", err)
	}
	streamMsgGets, err := watcher.Conn.SubscribeSync("$JS.API.STREAM.MSG.GET.>")
	if err != nil {
		t.Fatalf("subscribe to the stream message gets: %v", err)
	}
	if err := watcher.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscriptions: %v", err)
	}

	revision, err := kv.Put(key, []byte("live"))
	if err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
	entry, err := kv.Get(key)
	if err != nil || string(entry.Value()) != "live" || entry.Revision() != revision {
		t.Fatalf("Get(%s) = %v, %v; want %q at revision %d", key, entry, err, "live", revision)
	}
	if entry, err := kv.GetRevision(key, revision); err != nil || string(entry.Value()) != "live" {
		t.Fatalf("GetRevision(%s, %d) = %v, %v; want %q", key, revision, entry, err, "live")
	}
	if _, err := kv.Get("ses_absent"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("Get(ses_absent) answered %v, want nats.ErrKeyNotFound", err)
	}
	if err := kv.Delete(key); err != nil {
		t.Fatalf("delete %s: %v", key, err)
	}
	if _, err := kv.Get(key); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("Get(%s) after its delete answered %v, want nats.ErrKeyNotFound", key, err)
	}
	if _, err := kv.Create(key, []byte("again")); err != nil {
		t.Fatalf("Create(%s) over its delete marker: %v", key, err)
	}
	if entry, err := kv.Get(key); err != nil || string(entry.Value()) != "again" {
		t.Fatalf("Get(%s) after Create = %v, %v; want %q", key, entry, err, "again")
	}
	if _, err := kv.Create(key, []byte("third")); !errors.Is(err, nats.ErrKeyExists) || !IsCASConflict(err) {
		t.Fatalf("Create(%s) over a live value answered %v, want nats.ErrKeyExists", key, err)
	}

	if sent := requestFor(t, directGets, stream, noRequestFor); sent != nil {
		t.Fatalf("the client that reads with stream message gets sent the direct get %s", sent.Subject)
	}
	if requestFor(t, streamMsgGets, stream, testwait.Remaining(t, 30*time.Second)) == nil {
		t.Fatalf("the client that reads with stream message gets sent no stream message get of %s", stream)
	}

	other, err := watcher.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	plain, err := OpenKeyValue(testwait.Context(t), watcher.Conn, other, bucket)
	if err != nil {
		t.Fatalf("open %s on the second connection: %v", bucket, err)
	}
	if _, err := plain.Get(key); err != nil {
		t.Fatalf("the plain client's Get(%s): %v", key, err)
	}
	if requestFor(t, directGets, stream, testwait.Remaining(t, 30*time.Second)) == nil {
		t.Fatalf("the plain client's Get(%s) drew no direct get on the wire, so the reading cannot see one", key)
	}
}

// A write under its caller's context (PutWithin, CreateWithin) goes through the jetstream handle,
// and on a client with stream message reads CreateWithin creates without a direct get as well:
// over a delete marker and over a live value it reads the marker from the stream's leader
// (newestMarkerWithin), where nats.go's jetstream Create would read it with a direct get. The
// control is a plain client's CreateWithin over a marker, which sends one.
func TestABoundCreateOnAClientWithStreamMessageReadsSendsNoDirectGet(t *testing.T) {
	t.Parallel()
	const bucket = "kv_message_reads_bound"
	const key = "ses_bound"
	stream := "KV_" + bucket
	uri := testnats.URL(t)
	kv := withinBucket(t, uri, bucket, nil, WithStreamMessageReads())

	watcher, err := Connect([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the second connection: %v", err)
	}
	t.Cleanup(watcher.Close)
	directGets, err := watcher.Conn.SubscribeSync("$JS.API.DIRECT.GET.>")
	if err != nil {
		t.Fatalf("subscribe to the direct gets: %v", err)
	}
	if err := watcher.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	ctx := testwait.Context(t)
	if _, err := kv.PutWithin(ctx, key, []byte("live")); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
	if err := kv.DeleteWithin(ctx, key); err != nil {
		t.Fatalf("delete %s: %v", key, err)
	}
	if _, err := kv.CreateWithin(ctx, key, []byte("again")); err != nil {
		t.Fatalf("a bound Create(%s) over its delete marker: %v", key, err)
	}
	if entry, err := kv.Get(key); err != nil || string(entry.Value()) != "again" {
		t.Fatalf("Get(%s) after the bound Create = %v, %v; want %q", key, entry, err, "again")
	}
	if _, err := kv.CreateWithin(ctx, key, []byte("third")); !errors.Is(err, nats.ErrKeyExists) || !IsCASConflict(err) {
		t.Fatalf("a bound Create(%s) over a live value answered %v, want nats.ErrKeyExists", key, err)
	}
	if sent := requestFor(t, directGets, stream, noRequestFor); sent != nil {
		t.Fatalf("the bound Create of the client that reads with stream message gets sent the direct get %s", sent.Subject)
	}

	other, err := watcher.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	plain, err := OpenKeyValue(ctx, watcher.Conn, other, bucket)
	if err != nil {
		t.Fatalf("open %s on the second connection: %v", bucket, err)
	}
	if err := plain.Delete(key); err != nil {
		t.Fatalf("the plain client's delete of %s: %v", key, err)
	}
	if _, err := plain.CreateWithin(ctx, key, []byte("plain")); err != nil {
		t.Fatalf("the plain client's bound Create(%s) over its delete marker: %v", key, err)
	}
	if requestFor(t, directGets, stream, testwait.Remaining(t, 30*time.Second)) == nil {
		t.Fatalf("the plain client's bound Create(%s) drew no direct get on the wire, so the reading cannot see one", key)
	}
}

// markerGets is the legacy handle of a bucket on a client with stream message reads, its reads of
// a key's newest message from the stream's leader (LeaderReads: the read of a delete marker in
// CreateWithin, newestMarkerWithin) taken over by the row: each fails at once with nats.ErrTimeout
// (fail), or is held until the context it was given ends, or the row ends (released); or, with
// after set, is read from the leader as the handle would read it and then runs after. A read given
// no context fails at once too (except when passed through), and the row reads which context each
// read was given (given), whether that context had already ended when the read began (ended), and
// when it began (began), read after ended, so a read that found its context ended began no earlier
// than the moment it found that.
// Every other call is the handle's own.
type markerGets struct {
	streamMessageReads
	// leader is the handle as it was before the row took its reads over, whose own read from the
	// leader a read passed through makes.
	leader   KeyValue
	fail     bool
	after    func()
	released chan struct{}
	mu       sync.Mutex
	// gets counts the reads from the leader; given is the context the last one was given, nil for
	// none, ended says whether given had already ended when that read began, and began is when it
	// began.
	gets  int
	given context.Context
	ended bool
	began time.Time
}

func (g *markerGets) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	g.mu.Lock()
	g.gets++
	g.given = ctx
	g.ended = ctx != nil && ctx.Err() != nil
	g.began = time.Now()
	g.mu.Unlock()
	if g.after != nil {
		entry, err := g.leader.NewestFromLeader(ctx, key)
		g.after()
		return entry, err
	}
	if g.fail || ctx == nil {
		return nil, nats.ErrTimeout
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-g.released:
		return nil, nats.ErrTimeout
	}
}

// read is the number of reads from the leader made and the context the last was given.
func (g *markerGets) read() (int, context.Context) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.gets, g.given
}

// lastRead says whether the context the last read from the leader was given had already ended
// when that read began, so the read held nothing, and when that read began.
func (g *markerGets) lastRead() (ended bool, began time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ended, g.began
}

// markerGetsOn replaces the legacy handle of kv, a handle on a client with stream message reads,
// with markerGets over it, so the reads kv makes from the stream's leader are the row's, and
// returns it. A read still held when the row ends is released then.
func markerGetsOn(t *testing.T, kv *KeyValue, fail bool) *markerGets {
	t.Helper()
	reads, ok := kv.legacy.(streamMessageReads)
	if !ok {
		t.Fatalf("the handle's legacy handle is %T, not stream message reads", kv.legacy)
	}
	gets := &markerGets{streamMessageReads: reads, leader: *kv, fail: fail, released: make(chan struct{})}
	t.Cleanup(func() { close(gets.released) })
	kv.legacy = gets
	return gets
}

// liveBucket is a bucket on a client with stream message reads whose key holds a live value, and
// the client's own handle on it.
func liveBucket(t *testing.T, bucket, key string) KeyValue {
	t.Helper()
	kv := withinBucket(t, testnats.URL(t), bucket, nil, WithStreamMessageReads())
	if _, err := kv.Put(key, []byte("live")); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
	return kv
}

// CreateWithin's marker read on a client with stream message reads takes the caller's context:
// over a live value the write is refused, and the read of the marker from the stream's leader
// (newestMarkerWithin) is sent with a context that ends no later than the caller's deadline, so a
// read the server holds ends with the caller and the Create answers nats.ErrKeyExists. A read sent
// with no context would run on its own 10 s.
//
// The caller's 1 s deadline also bounds the first write, the one the live value refuses, whose send
// ends noStreamMargin before that deadline (writtenWithin). An attempt whose marker read began at or
// after the caller's deadline less noStreamMargin cannot be judged on whether that read's context
// had ended: its first write may have run into that end, and the read's context may rightly have
// ended. Which attempts those are is read from the caller's own deadline and the moment the read
// began, never from the context the Create handed the read. Such an attempt is still judged on
// everything else: the context the Create handed its read must end no later than the caller's
// deadline, and its answer must be the live value's refusal or the end of the first write's window
// (context.DeadlineExceeded); any other context or answer fails the row. Only then is it made
// again, under the shared wait (testwait.Until), each attempt with a deadline of its own. A read
// begun earlier is judged in full, and one handed a context already ended while the caller's
// window was still open fails the row.
func TestABoundCreatesMarkerReadTakesTheCallersContext(t *testing.T) {
	// Not parallel: an attempt counts only when its marker read starts before the caller's 1 s
	// deadline less noStreamMargin.
	const key = "ses_live"
	kv := liveBucket(t, "kv_marker_read_ctx", key)
	gets := markerGetsOn(t, &kv, false)
	var (
		given     context.Context
		n         int
		err       error
		readEnded bool
		readBegan time.Time
		callerEnd time.Time
		open      time.Time
	)
	// requireReadContext fails the row when the marker read was sent with no context, or with one
	// that ends after the caller's deadline.
	requireReadContext := func(attempt string) {
		t.Helper()
		if given == nil {
			t.Fatalf("%s: the bound Create's marker read was sent with no context, so it runs on its own RequestTimeout past the caller's deadline", attempt)
		}
		if readEnd, ok := given.Deadline(); !ok || readEnd.After(callerEnd) {
			t.Fatalf("%s: the marker read's context ends at %v (has deadline %t), after the caller's %v", attempt, readEnd, ok, callerEnd)
		}
	}
	refused := func(err error) bool { return errors.Is(err, nats.ErrKeyExists) && IsCASConflict(err) }
	testwait.Until(t, "an attempt whose marker read began before its caller's 1 s deadline less noStreamMargin (the last read is that attempt's marker reads, how far before that moment the last began, and its answer)", func() (string, bool) {
		before, _ := gets.read()
		// No shared wait: the caller's 1 s deadline ends the held marker read, the row's subject.
		attempt, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, err = kv.CreateWithin(attempt, key, []byte("again"))
		after, last := gets.read()
		given, n = last, after-before
		readEnded, readBegan = gets.lastRead()
		callerEnd, _ = attempt.Deadline()
		open = callerEnd.Add(-noStreamMargin)
		late := n == 1 && !readBegan.Before(open)
		if late {
			requireReadContext("an attempt whose marker read began late")
			if !refused(err) && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("an attempt whose marker read began %s after the caller's deadline less noStreamMargin answered %v, want the live value's refusal (nats.ErrKeyExists) or the end of its first write's window (context.DeadlineExceeded)", readBegan.Sub(open), err)
			}
		}
		return fmt.Sprintf("%d marker reads, the last begun %s before the caller's deadline less noStreamMargin, answer %v", n, open.Sub(readBegan), err), !late
	})
	if n != 1 {
		t.Fatalf("the bound Create over a live value made %d marker reads, want one, so this row holds nothing", n)
	}
	if readEnded {
		t.Fatalf("the bound Create's marker read began over a context already ended, %s before the caller's deadline less noStreamMargin: the read was cut while its caller still waited", open.Sub(readBegan))
	}
	requireReadContext("the judged attempt")
	if !refused(err) {
		t.Fatalf("a bound Create over a live value whose marker read was held = %v, want nats.ErrKeyExists", err)
	}
}

// CreateWithin's marker read ends when the caller cancels, not only at the caller's deadline:
// over a live value the read is held until its context ends, the caller cancels it while it is
// held, and the read's context has ended the moment the cancel returns (a context derived from the
// caller's is cancelled with it). The Create then answers nats.ErrKeyExists, before the test
// binary's deadline. A read whose context kept the caller's deadline but not its cancel would run
// on until that deadline.
func TestABoundCreatesMarkerReadEndsWhenTheCallerCancels(t *testing.T) {
	t.Parallel()
	const key = "ses_live"
	kv := liveBucket(t, "kv_marker_read_cancel", key)
	gets := markerGetsOn(t, &kv, false)
	// No shared wait: the caller's own deadline, an hour out, so only the cancel ends the read.
	caller, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		_, err := kv.CreateWithin(caller, key, []byte("again"))
		answered <- err
	}()
	testwait.Until(t, "the bound Create's marker read to be sent", func() (int, bool) {
		n, _ := gets.read()
		return n, n > 0
	})
	cancel()
	n, given := gets.read()
	if n != 1 || given == nil {
		t.Fatalf("the bound Create made %d marker reads (context %v), want one with a context, so this row holds nothing", n, given)
	}
	if given.Err() == nil {
		t.Fatal("the marker read's context had not ended when the caller's cancel returned: it keeps running until its deadline after the caller gave up")
	}
	if err := testwait.Receive(t, "the bound Create's answer after the caller's cancel", answered); !errors.Is(err, nats.ErrKeyExists) || !IsCASConflict(err) {
		t.Fatalf("a bound Create over a live value whose caller cancelled during its marker read = %v, want nats.ErrKeyExists", err)
	}
}

// A CreateWithin whose marker read fails answers the refused write, as the legacy Create and
// nats.go's two Creates do, never a stored create: over a live value with the read from the
// leader failing at once (nats.ErrTimeout), the Create answers nats.ErrKeyExists and the key still
// holds its live value. A spent-proof create that answered a stored create here would report a
// proof spent with nothing written.
func TestABoundCreateWhoseMarkerReadFailsAnswersTheRefusedWrite(t *testing.T) {
	t.Parallel()
	const key = "ses_live"
	kv := liveBucket(t, "kv_marker_read_fails", key)
	gets := markerGetsOn(t, &kv, true)
	ctx := testwait.Context(t)
	revision, err := kv.CreateWithin(ctx, key, []byte("again"))
	if n, _ := gets.read(); n != 1 {
		t.Fatalf("the bound Create over a live value made %d marker reads, want one, so this row holds nothing", n)
	}
	if !errors.Is(err, nats.ErrKeyExists) || !IsCASConflict(err) {
		t.Fatalf("a bound Create over a live value whose marker read failed = revision %d, %v; want nats.ErrKeyExists", revision, err)
	}
	// The handle's reads from the leader go through the failing reads, so the key is read back
	// through its jetstream handle.
	entry, err := kv.WatchHandle().Get(ctx, key)
	if err != nil || string(entry.Value()) != "live" {
		t.Fatalf("read %s after the refused Create = %v, %v; want the live value", key, entry, err)
	}
}

// A CreateWithin on a client with stream message reads writes nothing over a delete marker once
// its caller has cancelled: the first write is refused (the key's last message is the marker), the
// marker read is sent as the handle sends it, the caller cancels the moment it returns, and the
// write over the marker must not go out, nor be counted on a counting handle's series, which holds
// the first write alone. The Create answers the caller's context.Canceled and the key stays
// deleted. A write over the marker sent with a context that does not end with the caller's would
// store the value after the caller gave up.
func TestABoundCreateWritesNothingOverAMarkerAfterItsCallerCancels(t *testing.T) {
	t.Parallel()
	const key = "ses_deleted"
	kv := liveBucket(t, "kv_marker_write_cancel", key)
	if err := kv.Delete(key); err != nil {
		t.Fatalf("delete %s: %v", key, err)
	}
	caller, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	gets := markerGetsOn(t, &kv, false)
	gets.after = cancel
	series := &sentCount{}
	revision, err := kv.CountingSends(series).CreateWithin(caller, key, []byte("again"))
	if n, given := gets.read(); n != 1 || given == nil {
		t.Fatalf("the bound Create over a delete marker made %d marker reads (context %v), want one with a context, so this row holds nothing", n, given)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("a bound Create over a delete marker whose caller cancelled after the marker read = revision %d, %v; want context.Canceled", revision, err)
	}
	entry, err := kv.WatchHandle().Get(testwait.Context(t), key)
	if !errors.Is(err, jetstream.ErrKeyNotFound) && !errors.Is(err, jetstream.ErrKeyDeleted) {
		t.Fatalf("read %s after the cancelled Create = %v, %v; want it still deleted: a write went out after the caller cancelled", key, entry, err)
	}
	if got := series.count.Load(); got != 1 {
		t.Fatalf("the cancelled Create counted %d sends, want 1: the write over the marker after the caller cancelled does not go out", got)
	}
}

// A CreateWithin on a client with stream message reads whose caller has already cancelled writes
// nothing: its first write must not go out. The Create answers the caller's context.Canceled and
// the key stays absent.
func TestABoundCreateByACancelledCallerWritesNothing(t *testing.T) {
	t.Parallel()
	const key = "ses_fresh"
	kv := liveBucket(t, "kv_create_cancelled_caller", "ses_other")
	// No shared wait: the caller is cancelled before its call, so it bounds no request.
	caller, cancel := context.WithCancel(context.Background())
	cancel()
	revision, err := kv.CreateWithin(caller, key, []byte("fresh"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("a bound Create by a caller that had cancelled = revision %d, %v; want context.Canceled", revision, err)
	}
	entry, err := kv.WatchHandle().Get(testwait.Context(t), key)
	if !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("read %s after a cancelled caller's Create = %v, %v; want it absent: the first write went out after the caller cancelled", key, entry, err)
	}
}
