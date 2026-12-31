package bus

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAClientWithStreamMessageReadsReadsAndCreatesWithNoDirectGet(t *testing.T) {
	t.Parallel()
	const bucket = "kv_message_reads"
	const key = "ses_live"
	stream := "KV_" + bucket
	uri := testnats.URL(t)
	client, err := Connect([]string{uri}, WithStreamMessageReads())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create bucket %s: %v", bucket, err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	watcher, err := Connect([]string{uri})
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

	if sent := requestBeforeMarker(t, client.Connection(), watcher.Connection(), directGets, stream); sent != nil {
		t.Fatalf("the client that reads with stream message gets sent the direct get %s", sent.Subject)
	}
	if requestFor(t, streamMsgGets, stream, testwait.Remaining(t, testwait.Margin())) == nil {
		t.Fatalf("the client that reads with stream message gets sent no stream message get of %s", stream)
	}

	other, err := watcher.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	plain, err := OpenKeyValue(t.Context(), watcher.Conn, other, bucket)
	if err != nil {
		t.Fatalf("open %s on the second connection: %v", bucket, err)
	}
	if _, err := plain.Get(key); err != nil {
		t.Fatalf("the plain client's Get(%s): %v", key, err)
	}
	if requestFor(t, directGets, stream, testwait.Remaining(t, testwait.Margin())) == nil {
		t.Fatalf("the plain client's Get(%s) drew no direct get on the wire, so the reading cannot see one", key)
	}
}

type markerGets struct {
	streamMessageReads
	leader   KeyValue
	fail     bool
	after    func()
	released chan struct{}
	mu       sync.Mutex
	gets     int
	given    context.Context
}

func (g *markerGets) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	g.mu.Lock()
	g.gets++
	g.given = ctx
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

func (g *markerGets) read() (int, context.Context) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.gets, g.given
}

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

func liveBucket(t *testing.T, bucket, key string) KeyValue {
	t.Helper()
	kv := withinBucket(t, testnats.URL(t), bucket, nil, WithStreamMessageReads())
	if _, err := kv.Put(key, []byte("live")); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
	return kv
}

func TestABoundCreatesMarkerReadEndsWhenTheCallerCancels(t *testing.T) {
	t.Parallel()
	const key = "ses_live"
	kv := liveBucket(t, "kv_marker_read_cancel", key)
	gets := markerGetsOn(t, &kv, false)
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

func TestABoundCreateWhoseMarkerReadFailsAnswersTheRefusedWrite(t *testing.T) {
	t.Parallel()
	const key = "ses_live"
	kv := liveBucket(t, "kv_marker_read_fails", key)
	gets := markerGetsOn(t, &kv, true)
	revision, err := kv.CreateWithin(t.Context(), key, []byte("again"))
	if n, _ := gets.read(); n != 1 {
		t.Fatalf("the bound Create over a live value made %d marker reads, want one, so this row holds nothing", n)
	}
	if !errors.Is(err, nats.ErrKeyExists) || !IsCASConflict(err) {
		t.Fatalf("a bound Create over a live value whose marker read failed = revision %d, %v; want nats.ErrKeyExists", revision, err)
	}
	entry, err := kv.WatchHandle().Get(t.Context(), key)
	if err != nil || string(entry.Value()) != "live" {
		t.Fatalf("read %s after the refused Create = %v, %v; want the live value", key, entry, err)
	}
}

func TestABoundCreateWritesNothingOverAMarkerAfterItsCallerCancels(t *testing.T) {
	t.Parallel()
	const key = "ses_deleted"
	kv := liveBucket(t, "kv_marker_write_cancel", key)
	if err := kv.Delete(key); err != nil {
		t.Fatalf("delete %s: %v", key, err)
	}
	caller, cancel := context.WithCancel(context.Background())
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
	entry, err := kv.WatchHandle().Get(t.Context(), key)
	if !errors.Is(err, jetstream.ErrKeyNotFound) && !errors.Is(err, jetstream.ErrKeyDeleted) {
		t.Fatalf("read %s after the cancelled Create = %v, %v; want it still deleted: a write went out after the caller cancelled", key, entry, err)
	}
	if got := series.count.Load(); got != 1 {
		t.Fatalf("the cancelled Create counted %d sends, want 1: the write over the marker after the caller cancelled does not go out", got)
	}
}

func TestABoundCreateByACancelledCallerWritesNothing(t *testing.T) {
	t.Parallel()
	const key = "ses_fresh"
	kv := liveBucket(t, "kv_create_cancelled_caller", "ses_other")
	caller, cancel := context.WithCancel(context.Background())
	cancel()
	revision, err := kv.CreateWithin(caller, key, []byte("fresh"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("a bound Create by a caller that had cancelled = revision %d, %v; want context.Canceled", revision, err)
	}
	entry, err := kv.WatchHandle().Get(t.Context(), key)
	if !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("read %s after a cancelled caller's Create = %v, %v; want it absent: the first write went out after the caller cancelled", key, entry, err)
	}
}

type wrongLastUpdates struct {
	nats.KeyValue
	bucket  string
	updates int
}

func (kv *wrongLastUpdates) Bucket() string { return kv.bucket }

func (kv *wrongLastUpdates) Update(string, []byte, uint64) (uint64, error) {
	kv.updates++
	return 0, &nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 7"}
}

type refusedLastMessage struct {
	nats.JetStreamContext
	err error
}

func (js refusedLastMessage) GetLastMsg(string, string, ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	return nil, js.err
}

func TestACreateWhoseMarkerReadIsUncertainAnswersTheKeyExists(t *testing.T) {
	t.Parallel()
	const bucket, key = "kv_message_reads_refused", "ses_live"
	read := jsAPI("STREAM.MSG.GET", "KV_"+bucket)
	for _, row := range []struct {
		name string
		read error
		want error
	}{
		{"control: a refusal only the marker's read could have drawn", grantRefusalOf(read), ErrPublishDenied},
		{"a refusal another send could have drawn as well", uncertainRefusalOf(read), nats.ErrKeyExists},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			updates := &wrongLastUpdates{bucket: bucket}
			reads := streamMessageReads{KeyValue: updates, js: refusedLastMessage{err: row.read}}
			revision, err := reads.Create(key, []byte("live"))
			if revision != 0 || !errors.Is(err, row.want) || errors.Is(err, ErrPublishDenied) != errors.Is(row.want, ErrPublishDenied) || updates.updates != 1 {
				t.Fatalf("a Create whose marker read answered %v = revision %d, %v after %d updates; want %v after its one update", row.read, revision, err, updates.updates, row.want)
			}
		})
	}
}
