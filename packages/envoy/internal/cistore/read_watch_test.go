//go:build testhooks

package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type countedReadWatches struct {
	jetstream.KeyValue
	mu     sync.Mutex
	opened int
}

func (k *countedReadWatches) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	if keys == readRequestKeys {
		k.mu.Lock()
		k.opened++
		k.mu.Unlock()
	}
	return k.KeyValue.Watch(ctx, keys, opts...)
}

func (k *countedReadWatches) watches() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.opened
}

type countedReadStreamStates struct {
	jetstream.JetStream
	reads atomic.Int32
}

func (s *countedReadStreamStates) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	s.reads.Add(1)
	return s.JetStream.Stream(ctx, name)
}

type countedNewestRead struct {
	natsgo.KeyValue
	kv    bus.KeyValue
	reads atomic.Int32
}

func (k *countedNewestRead) LastRevisionFromLeader(ctx context.Context, keys string) (uint64, error) {
	k.reads.Add(1)
	return k.kv.LastRevisionFromLeader(ctx, keys)
}

type heldLiveReads struct {
	jetstream.KeyValue
	released chan struct{}
}

func (k heldLiveReads) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err != nil || keys != readRequestKeys {
		return watcher, err
	}
	updates := make(chan jetstream.KeyValueEntry)
	go func() {
		defer close(updates)
		live := false
		for entry := range watcher.Updates() {
			if live {
				<-k.released
			}
			live = live || entry == nil
			updates <- entry
		}
	}()
	return heldWatcher{KeyWatcher: watcher, updates: updates}, nil
}

type heldWatcher struct {
	jetstream.KeyWatcher
	updates chan jetstream.KeyValueEntry
}

func (w heldWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

type releasingNewestRead struct {
	natsgo.KeyValue
	kv       bus.KeyValue
	armed    *atomic.Bool
	released chan struct{}
}

func (k releasingNewestRead) LastRevisionFromLeader(ctx context.Context, keys string) (uint64, error) {
	revision, err := k.kv.LastRevisionFromLeader(ctx, keys)
	if k.armed.CompareAndSwap(true, false) {
		close(k.released)
	}
	return revision, err
}

func newReadWatch(t *testing.T) *ReadWatch {
	t.Helper()
	reads := NewReadWatch(logging.New("writer"))
	ended := testwait.Context(t)
	t.Cleanup(func() { reads.End(ended) })
	return reads
}

func askRead(t *testing.T, s *Store, h head) contracts.CIReadRequest {
	t.Helper()
	ciHead := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	if written, err := s.requestRead(t.Context(), ciHead); err != nil || !written {
		t.Fatalf("write the read request of %s: %t, %v", h.key(), written, err)
	}
	entry, held := readRequestOf(t, s, h)
	if !held {
		t.Fatalf("the bucket holds no read request of %s after its write", h.key())
	}
	return contracts.CIReadRequest{Head: ciHead, Revision: entry.Revision(), Created: entry.Created()}
}

func sameReads(got, want []contracts.CIReadRequest) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i].Head != want[i].Head || got[i].Revision != want[i].Revision || !got[i].Created.Equal(want[i].Created) {
			return false
		}
	}
	return true
}

func TestALaterReadListingAnswersTheBucketWithoutOpeningAnotherWatch(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	counted := &countedReadWatches{}
	states := &countedReadStreamStates{}
	newest := &countedNewestRead{}
	writer := dispatchWriter(t, conn, WithWriterBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
		counted.KeyValue = kv.WatchHandle()
		states.JetStream = kv.Streams()
		newest.KeyValue, newest.kv = kv.Legacy(), kv
		return bus.NewKeyValue(newest, counted, states)
	}))
	reads := writer.requests.reads
	reads.watcher = kvwatch.New("ci read requests", writer.store.kv(), readCache{reads},
		kvwatch.WithKeys(readRequestKeys), kvwatchtest.WithoutStreamProbe())
	reads.watcher.Start()
	list := func() []contracts.CIReadRequest {
		t.Helper()
		listed, err := writer.ReadRequests(testwait.Context(t))
		if err != nil {
			t.Fatalf("list the read requests: %v", err)
		}
		return listed
	}

	first := askRead(t, s, head{"example-org", "example-repo", "61", "5e1d000000000000000000000000000000000061"})
	if listed := list(); !sameReads(listed, []contracts.CIReadRequest{first}) {
		t.Fatalf("the first listing answered %+v, want the one request the bucket holds, %+v", listed, first)
	}

	states.reads.Store(0)
	newest.reads.Store(0)
	second := askRead(t, s, head{"example-org", "example-repo", "62", "5e1d000000000000000000000000000000000062"})
	if err := writer.DoneReading(t.Context(), first); err != nil {
		t.Fatalf("delete the first request: %v", err)
	}
	if listed := list(); !sameReads(listed, []contracts.CIReadRequest{second}) {
		t.Fatalf("the listing after one request was written and the other deleted answered %+v, want only the one written, %+v", listed, second)
	}
	if listed := list(); !sameReads(listed, []contracts.CIReadRequest{second}) {
		t.Fatalf("the third listing answered %+v, want %+v", listed, second)
	}
	if opened := counted.watches(); opened != 1 {
		t.Fatalf("three listings opened %d watches of the read requests, want the first listing's one", opened)
	}
	if got := newest.reads.Load(); got != 2 {
		t.Fatalf("two same-stream listings read the leader barrier %d times, want one per listing", got)
	}
	if got := states.reads.Load(); got != 2 {
		t.Fatalf("two same-stream listings read stream metadata %d times, want one storage-identity confirmation per listing", got)
	}
}

func TestAReadListingGoesOnFromItsWatchPastANewestEntryTheLeaderCannotRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ended bool
	}{
		{"the newest request", false},
		{"the deletion that ended the newest request", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			s := openStore(t, conn)
			want := []contracts.CIReadRequest{
				askRead(t, s, head{"example-org", "example-repo", "71", "5e1d000000000000000000000000000000000071"}),
				askRead(t, s, head{"example-org", "example-repo", "72", "5e1d000000000000000000000000000000000072"}),
			}
			unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
			writer := dispatchWriter(t, testnats.Connect(t, unread.URL()))
			var logs logtest.Buffer
			writer.requests.reads.logger = logging.NewWithWriter("test", &logs)
			list := func(when string, warned int) {
				t.Helper()
				if listed, err := writer.ReadRequests(testwait.Context(t)); err != nil || !sameReads(listed, want) {
					t.Fatalf("%s, the listing answered %+v (%v), want %+v", when, listed, err, want)
				}
				if lines := warnings(&logs, readNewestUnread); len(lines) != warned {
					t.Fatalf("%s, the log holds %d lines on an unread newest entry, want %d:\n%s", when, len(lines), warned, logs.String())
				}
			}
			list("with every entry read", 0)
			if row.ended {
				if err := writer.DoneReading(t.Context(), want[1]); err != nil {
					t.Fatalf("end the newest request: %v", err)
				}
				want = want[:1]
				list("after the newest request ended", 0)
			}
			for spell := 1; spell <= 2; spell++ {
				unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, readRequestKeys), -1)
				list("beside the unread newest entry", spell)
				list("beside it once more", spell)
				unread.Heal()
				list("once the leader reads it", spell)
			}
		})
	}
}

func TestPassBoundWritersShareTheReadWatch(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	requests := newVerifyWatch(t)
	counted := &countedReadWatches{}
	var wrapped sync.Once
	wrap := WithWriterBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
		wrapped.Do(func() { counted.KeyValue = kv.WatchHandle() })
		return bus.NewKeyValue(kv.Legacy(), counted, kv.Streams())
	})
	open := func() *Writer {
		t.Helper()
		writer, err := OpenWriter(conn, js, logging.New("writer"), requests, wrap)
		if err != nil {
			t.Fatalf("open a pass-bound writer: %v", err)
		}
		return writer
	}
	list := func(writer *Writer, want []contracts.CIReadRequest) {
		t.Helper()
		if listed, err := writer.ReadRequests(testwait.Context(t)); err != nil || !sameReads(listed, want) {
			t.Fatalf("a pass-bound writer listed %+v (%v), want %+v", listed, err, want)
		}
	}

	first := askRead(t, s, head{"example-org", "example-repo", "67", "5e1d000000000000000000000000000000000067"})
	list(open(), []contracts.CIReadRequest{first})
	second := askRead(t, s, head{"example-org", "example-repo", "68", "5e1d000000000000000000000000000000000068"})
	next := open()
	if err := next.DoneReading(t.Context(), first); err != nil {
		t.Fatalf("delete the first pass's request through the next writer: %v", err)
	}
	list(next, []contracts.CIReadRequest{second})
	list(open(), []contracts.CIReadRequest{second})
	if opened := counted.watches(); opened != 1 {
		t.Fatalf("three pass-bound writers opened %d read watches, want one shared through VerifyWatch", opened)
	}
}

func TestAReadListingWaitsForItsWatchToDeliverARequestWrittenBeforeIt(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	released := make(chan struct{})
	var armed atomic.Bool
	t.Cleanup(func() {
		if armed.CompareAndSwap(true, false) {
			close(released)
		}
	})
	writer := dispatchWriter(t, conn, WithWriterBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
		newest := releasingNewestRead{KeyValue: kv.Legacy(), kv: kv, armed: &armed, released: released}
		return bus.NewKeyValue(newest, heldLiveReads{KeyValue: kv.WatchHandle(), released: released}, kv.Streams())
	}))
	list := func() []contracts.CIReadRequest {
		t.Helper()
		listed, err := writer.ReadRequests(testwait.Context(t))
		if err != nil {
			t.Fatalf("list the read requests: %v", err)
		}
		return listed
	}
	first := askRead(t, s, head{"example-org", "example-repo", "65", "5e1d000000000000000000000000000000000065"})
	if listed := list(); !sameReads(listed, []contracts.CIReadRequest{first}) {
		t.Fatalf("the first listing answered %+v, want %+v", listed, first)
	}

	second := askRead(t, s, head{"example-org", "example-repo", "66", "5e1d000000000000000000000000000000000066"})
	armed.Store(true)
	if listed := list(); !sameReads(listed, []contracts.CIReadRequest{first, second}) {
		t.Fatalf("a listing while its watch held back the delivery of a request written before it answered %+v, want both requests, %+v and %+v", listed, first, second)
	}
}

func TestAReadListingForgetsARequestOlderThanTheBucketsMaxAge(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	stored := askRead(t, s, head{"example-org", "example-repo", "63", "5e1d000000000000000000000000000000000063"})
	reads := newReadWatch(t)
	now := stored.Created
	reads.now = func() time.Time { return now }
	kv := dispatchWriter(t, conn).store.kv()
	list := func() []contracts.CIReadRequest {
		t.Helper()
		listed, err := reads.list(testwait.Context(t), kv)
		if err != nil {
			t.Fatalf("list the read requests: %v", err)
		}
		return listed
	}
	if listed := list(); !sameReads(listed, []contracts.CIReadRequest{stored}) {
		t.Fatalf("the first listing answered %+v, want the request, %+v", listed, stored)
	}

	maxAge := bucketMaxAge(t, conn)
	now = stored.Created.Add(maxAge + time.Minute)
	if listed := list(); len(listed) != 0 {
		t.Fatalf("a listing past the bucket's MaxAge %v since the request was written answered %+v, want it forgotten", maxAge, listed)
	}
}

func TestAReadListingMakesAgainAWatchWhoseConnectionClosed(t *testing.T) {
	t.Parallel()
	url := serverURL(t)
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	stored := askRead(t, s, head{"example-org", "example-repo", "64", "5e1d000000000000000000000000000000000064"})
	reads := newReadWatch(t)
	kvOn := func() bus.KeyValue {
		c := testnats.Connect(t, url)
		t.Cleanup(c.Close)
		return dispatchWriter(t, c).store.kv()
	}

	first := kvOn()
	if listed, err := reads.list(testwait.Context(t), first); err != nil || !sameReads(listed, []contracts.CIReadRequest{stored}) {
		t.Fatalf("the first listing answered %+v (%v), want %+v", listed, err, stored)
	}
	first.Conn().Close()
	testwait.Until(t, "the watcher on the closed connection to end", func() (error, bool) {
		err := reads.watcher.Err()
		return err, err != nil
	})

	listed, err := reads.list(testwait.Context(t), kvOn())
	if err != nil || !sameReads(listed, []contracts.CIReadRequest{stored}) {
		t.Fatalf("the listing on a live connection after the watch ended answered %+v (%v), want it to make the watch again and list %+v", listed, err, stored)
	}
}

func TestAReadListingAfterItsWatchEndedSaysSo(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	openStore(t, conn)
	writer := dispatchWriter(t, conn)
	if _, err := writer.ReadRequests(testwait.Context(t)); err != nil {
		t.Fatalf("the listing before the end: %v", err)
	}
	writer.requests.End(testwait.Context(t))
	if listed, err := writer.ReadRequests(testwait.Context(t)); !errors.Is(err, errReadWatchEnded) {
		t.Fatalf("the listing after the watch ended answered %+v (%v), want %v", listed, err, errReadWatchEnded)
	}
	if listed, err := writer.VerifyRequests(testwait.Context(t)); !errors.Is(err, errVerifyWatchEnded) {
		t.Fatalf("the verify listing after the watch ended answered %+v (%v), want %v", listed, err, errVerifyWatchEnded)
	}
}

type failedFirstReadWatch struct {
	jetstream.KeyValue
	failed atomic.Bool
	err    error
}

func (k *failedFirstReadWatch) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	if keys == readRequestKeys && k.failed.CompareAndSwap(false, true) {
		return nil, k.err
	}
	return k.KeyValue.Watch(ctx, keys, opts...)
}

func TestAReadWatchRepairSurvivesItsListingDeadline(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	want := askRead(t, s, head{"example-org", "example-repo", "71", "5e1d000000000000000000000000000000000071"})
	proxy := testnats.StartProxy(t, serverURL(t))
	relayed := testnats.Connect(t, proxy.URL())
	t.Cleanup(relayed.Close)
	fake := clocktest.New(time.Now())
	firstFailure := errors.New("first read consumer creation failed")
	writer := dispatchWriter(t, relayed, WithWriterClock(fake), WithWriterBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(kv.Legacy(), &failedFirstReadWatch{KeyValue: kv.WatchHandle(), err: firstFailure}, kv.Streams())
	}))
	writer.requests.reads.now = fake.Now
	if _, err := writer.VerifyRequests(testwait.Context(t)); err != nil {
		t.Fatalf("make the independent verify watch healthy: %v", err)
	}
	watcher, err := writer.requests.reads.watcherOn(writer.store.kv())
	if err != nil {
		t.Fatalf("start the child read watch: %v", err)
	}
	if err := watcher.WaitReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the actual first background start: %v", err)
	}
	if err := watcher.Err(); !errors.Is(err, firstFailure) {
		t.Fatalf("the actual first background start = %v, want its consumer creation failure", err)
	}
	if !writer.requests.watcher.Following() || writer.requests.reads.watcher.Following() {
		t.Fatal("the schedule needs a healthy verify watch and a failed read watch before repair")
	}
	creates := testnats.FollowConsumerCreates(t, conn, "KV_"+bus.CIStateBucket)
	metadata := proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket, "")
	t.Cleanup(metadata.Release)
	creation := proxy.Withhold("", readRequestKeys)
	t.Cleanup(creation.Release)
	type answer struct {
		listed []contracts.CIReadRequest
		err    error
	}
	listing := make(chan answer, 1)
	go func() {
		listed, err := writer.ReadRequests(testwait.Context(t))
		listing <- answer{listed, err}
	}()
	testwait.Receive(t, "the repair's metadata request", metadata.Held())
	fake.Advance(200 * time.Millisecond)
	metadata.Release()
	testwait.Receive(t, "the repair's consumer creation", creation.Held())
	fake.Advance(RecordWait - 200*time.Millisecond)
	if got := testwait.Receive(t, "the listing to finish at its own four-second deadline", listing); !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("the listing over a held repair answered %+v (%v), want its deadline", got.listed, got.err)
	}
	fake.Advance(100 * time.Millisecond)
	second := make(chan answer, 1)
	go func() {
		listed, err := writer.ReadRequests(testwait.Context(t))
		second <- answer{listed, err}
	}()
	creation.Release()
	got := testwait.Receive(t, "a later caller to share the repair that outlived the first caller", second)
	if got.err != nil || !sameReads(got.listed, []contracts.CIReadRequest{want}) {
		t.Fatalf("the later caller answered %+v (%v), want the repaired listing %+v without restarting its setup", got.listed, got.err, want)
	}
	var readCreates int
	for _, create := range creates.Take(t) {
		if create.FilterSubject == "$KV."+bus.CIStateBucket+"."+readRequestKeys {
			readCreates++
		}
	}
	if readCreates != 1 {
		t.Fatalf("recovery across two callers created %d read consumers, want one shared repair", readCreates)
	}
	if !writer.requests.watcher.Following() {
		t.Fatal("repairing the read watch disturbed the healthy verify watch")
	}
}

func replaceReadWatchRequests(t *testing.T, conn *natsgo.Conn, heads ...head) []contracts.CIReadRequest {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream for replacement: %v", err)
	}
	if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
		t.Fatalf("delete the old read-request stream: %v", err)
	}
	kv := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{
		Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour,
	})
	requests := make([]contracts.CIReadRequest, 0, len(heads))
	for _, h := range heads {
		body, err := json.Marshal(readRequest{Kind: readKeyPrefix, Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha})
		if err != nil {
			t.Fatalf("encode a replacement request: %v", err)
		}
		key := readKey(h.owner, h.repo, h.number, h.sha)
		if _, err := kv.Create(key, body); err != nil {
			t.Fatalf("create a replacement request: %v", err)
		}
		entry, err := kv.Get(key)
		if err != nil {
			t.Fatalf("read a replacement request: %v", err)
		}
		requests = append(requests, contracts.CIReadRequest{
			Head:     contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha},
			Revision: entry.Revision(),
			Created:  entry.Created(),
		})
	}
	return requests
}

type replacingNewestRead struct {
	natsgo.KeyValue
	kv     bus.KeyValue
	before func()
	after  func()
}

func (k *replacingNewestRead) LastRevisionFromLeader(ctx context.Context, keys string) (uint64, error) {
	if k.before != nil {
		before := k.before
		k.before = nil
		before()
	}
	revision, err := k.kv.LastRevisionFromLeader(ctx, keys)
	if k.after != nil {
		after := k.after
		k.after = nil
		after()
	}
	return revision, err
}

func TestAReadListingDoesNotUseAnotherStorageIncarnationsAppliedRevision(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"before the leader barrier", "during the leader barrier", "after the leader barrier"} {
		t.Run(when, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openStore(t, conn)
			h := head{"example-org", "example-repo", "72", "5e1d000000000000000000000000000000000072"}
			old := askRead(t, s, h)
			for range 20 {
				if _, err := s.kv().Put("padding", []byte("{}")); err != nil {
					t.Fatalf("advance the old stream beyond the replacement's revision: %v", err)
				}
			}
			writer := dispatchWriter(t, conn)
			reads := writer.requests.reads
			base := writer.store.kv()
			reads.watcher = kvwatch.New("ci read requests", base, readCache{reads},
				kvwatch.WithKeys(readRequestKeys), kvwatchtest.WithoutStreamProbe())
			reads.watcher.Start()
			if listed, err := writer.ReadRequests(testwait.Context(t)); err != nil || !sameReads(listed, []contracts.CIReadRequest{old}) {
				t.Fatalf("read the old stream before replacement: %+v (%v), want %+v", listed, err, old)
			}
			oldStream := streamOf(t, writer)
			var want []contracts.CIReadRequest
			replace := func() {
				want = replaceReadWatchRequests(t, conn, h,
					head{"example-org", "example-repo", "73", "5e1d000000000000000000000000000000000073"})
			}
			if when != "before the leader barrier" {
				newest := &replacingNewestRead{KeyValue: base.Legacy(), kv: base}
				if when == "during the leader barrier" {
					newest.before = replace
				} else {
					newest.after = replace
				}
				writer.store.kv = func() bus.KeyValue {
					return bus.NewKeyValue(newest, base.WatchHandle(), base.Streams())
				}
			} else {
				replace()
			}
			if !reads.watcher.Following() {
				t.Fatal("the replacement control ran after the old watcher stopped following; it must run before its probe")
			}
			listed, err := writer.ReadRequests(testwait.Context(t))
			if len(want) != 2 || want[0].Revision != old.Revision || !want[0].Created.After(old.Created) {
				t.Fatalf("replacement did not reuse the old head and revision with a new Created: old %+v, new %+v", old, want)
			}
			if streamOf(t, writer) == oldStream {
				t.Fatal("the replacement kept the old storage incarnation")
			}
			if err == nil && !sameReads(listed, want) {
				t.Fatalf("a successful listing mixed the old storage's applied revision with the new storage's barrier: got %+v, want %+v, including the new Created and new request", listed, want)
			}
			if err != nil {
				listed, err = writer.ReadRequests(testwait.Context(t))
			}
			if err != nil || !sameReads(listed, want) {
				t.Fatalf("the listing after storage replacement answered %+v (%v), want the replacement's requests %+v", listed, err, want)
			}
		})
	}
}

func TestEndingTheVerifyWatchCancelsItsChildReadRepair(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	openStore(t, conn)
	proxy := testnats.StartProxy(t, serverURL(t))
	relayed := testnats.Connect(t, proxy.URL())
	t.Cleanup(relayed.Close)
	firstFailure := errors.New("first read consumer creation failed")
	writer := dispatchWriter(t, relayed, WithWriterBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(kv.Legacy(), &failedFirstReadWatch{KeyValue: kv.WatchHandle(), err: firstFailure}, kv.Streams())
	}))
	if _, err := writer.VerifyRequests(testwait.Context(t)); err != nil {
		t.Fatalf("start the parent verify watch: %v", err)
	}
	watcher, err := writer.requests.reads.watcherOn(writer.store.kv())
	if err != nil {
		t.Fatalf("start the child read watch: %v", err)
	}
	if err := watcher.WaitReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the actual first background start: %v", err)
	}
	if err := watcher.Err(); !errors.Is(err, firstFailure) {
		t.Fatalf("the actual first background start = %v, want its consumer creation failure", err)
	}
	metadata := proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket, "")
	defer metadata.Release()
	listing := make(chan error, 1)
	listCtx, cancelList := context.WithCancel(testwait.Context(t))
	defer cancelList()
	go func() {
		_, err := writer.ReadRequests(listCtx)
		listing <- err
	}()
	testwait.Receive(t, "the child repair's metadata request", metadata.Held())
	reads := writer.requests.reads
	reads.mu.Lock()
	repair := reads.repairing
	reads.mu.Unlock()
	if repair == nil {
		t.Fatal("the child metadata request has no process-owned repair")
	}
	ended := make(chan struct{}, 2)
	for range 2 {
		go func() {
			ctx, cancel := context.WithTimeout(testwait.Context(t), 200*time.Millisecond)
			defer cancel()
			writer.requests.End(ctx)
			ended <- struct{}{}
		}()
	}
	for range 2 {
		testwait.Receive(t, "concurrent End of both request watches", ended)
	}
	testwait.Receive(t, "the canceled child repair to finish", repair.done)
	cancelList()
	if err := testwait.Receive(t, "the listing whose process-owned repair ended", listing); !errors.Is(err, errReadWatchEnded) {
		t.Fatalf("the listing across its owner's End = %v, want the ended read-watch error rather than a repair left to its caller", err)
	}
	if _, err := writer.ReadRequests(testwait.Context(t)); !errors.Is(err, errReadWatchEnded) {
		t.Fatalf("the listing after End = %v, want the ended read-watch error", err)
	}
}
