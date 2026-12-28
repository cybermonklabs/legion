package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
		kvwatch.WithKeys(readRequestKeys), kvwatch.WithStreamProbeInterval(0))
	reads.life = lifeOf(conn)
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
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	writer := dispatchWriter(t, conn, WithWriterBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(kv.Legacy(), heldLiveReads{KeyValue: kv.WatchHandle(), released: released}, kv.Streams())
	}))
	first := askRead(t, s, head{"example-org", "example-repo", "65", "5e1d000000000000000000000000000000000065"})
	requireReads(t, writer, "at the first listing", first)

	second := askRead(t, s, head{"example-org", "example-repo", "66", "5e1d000000000000000000000000000000000066"})
	type answer struct {
		listed []contracts.CIReadRequest
		err    error
	}
	listing := make(chan answer, 1)
	ctx, reads := testwait.Context(t), writer.requests.reads
	go func() {
		listed, err := writer.ReadRequests(ctx)
		listing <- answer{listed, err}
	}()
	testwait.UntilBeforeAnswer(t, "the listing waits for its watch", "a listing whose watch holds back a request written before it", listing, func() (struct{}, bool) {
		reads.mu.Lock()
		defer reads.mu.Unlock()
		return struct{}{}, reads.advanced != nil
	})
	release()
	if got := testwait.Receive(t, "the listing after its watch delivered the request", listing); got.err != nil || !sameReads(got.listed, []contracts.CIReadRequest{first, second}) {
		t.Fatalf("the listing after its watch delivered the request answered %+v (%v), want %+v and %+v", got.listed, got.err, first, second)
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
	url := testnats.URL(t)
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
	proxy := testnats.StartProxy(t, testnats.URL(t))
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
				kvwatch.WithKeys(readRequestKeys), kvwatch.WithStreamProbeInterval(0))
			reads.life = lifeOf(conn)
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
	proxy := testnats.StartProxy(t, testnats.URL(t))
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
	if !errors.Is(repair.err, context.Canceled) {
		t.Fatalf("the child repair ended with %v, want its owner's End to cancel it", repair.err)
	}
	cancelList()
	if err := testwait.Receive(t, "the listing whose process-owned repair ended", listing); !errors.Is(err, errReadWatchEnded) {
		t.Fatalf("the listing across its owner's End = %v, want the ended read-watch error rather than a repair left to its caller", err)
	}
	if _, err := writer.ReadRequests(testwait.Context(t)); !errors.Is(err, errReadWatchEnded) {
		t.Fatalf("the listing after End = %v, want the ended read-watch error", err)
	}
}

func purgeReadRequest(t *testing.T, conn *natsgo.Conn, h head) {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	subject := "$KV." + bus.CIStateBucket + "." + readKey(h.owner, h.repo, h.number, h.sha)
	if err := js.PurgeStream("KV_"+bus.CIStateBucket, &natsgo.StreamPurgeRequest{Subject: subject}); err != nil {
		t.Fatalf("remove the read request of %s with no delete marker: %v", h.key(), err)
	}
}

func requireReads(t *testing.T, writer *Writer, when string, want ...contracts.CIReadRequest) {
	t.Helper()
	listed, err := writer.ReadRequests(testwait.Context(t))
	if err != nil || !sameReads(listed, want) {
		t.Fatalf("%s the listing answered %+v (%v), want %+v", when, listed, err, want)
	}
}

func TestAnAnsweredReadRequestWhoseKeyIsGoneIsNotListedAgain(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s, writer := openStore(t, conn), dispatchWriter(t, conn)
	h := head{"example-org", "example-repo", "71", "5e1d000000000000000000000000000000000071"}
	asked := askRead(t, s, h)
	requireReads(t, writer, "before its answer", asked)
	purgeReadRequest(t, conn, h)
	requireReads(t, writer, "before its answer, with its key gone", asked)

	if err := writer.DoneReading(t.Context(), asked); err != nil {
		t.Fatalf("delete the answered request: %v", err)
	}
	requireReads(t, writer, "after its answer")
	requireReads(t, writer, "at the next pass")

	again := askRead(t, s, h)
	requireReads(t, writer, "after a new request for the same head", again)
}

func TestAnAnsweredReadRequestWhoseKeyComesBackIsDeleted(t *testing.T) {
	t.Parallel()
	direct, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, direct)
	unread := kvwatchtest.StartUnreadKeys(t, testnats.URL(t), bus.CIStateBucket)
	conn := testnats.Connect(t, unread.URL())
	t.Cleanup(conn.Close)
	writer := dispatchWriter(t, conn)
	h := head{"example-org", "example-repo", "72", "5e1d000000000000000000000000000000000072"}
	key := readKey(h.owner, h.repo, h.number, h.sha)
	asked := askRead(t, s, h)
	requireReads(t, writer, "before its answer", asked)

	unread.Miss(key, -1)
	if err := writer.DoneReading(t.Context(), asked); err != nil {
		t.Fatalf("delete the answered request while the leader does not find its key: %v", err)
	}
	requireReads(t, writer, "while the leader does not find the key")
	if _, held := readRequestOf(t, s, h); !held {
		t.Fatal("control: the bucket lost the request, so this shows no key that comes back")
	}

	unread.Miss(key, 0)
	requireReads(t, writer, "once the leader finds the key again")
	if entry, held := readRequestOf(t, s, h); held {
		t.Fatalf("the bucket still holds the answered request at revision %d, which refuses each new request for its head", entry.Revision())
	}
	again := askRead(t, s, h)
	requireReads(t, writer, "after a new request for the same head", again)
}

func TestAReadListingDeletesAFewAnsweredRequestsAtATime(t *testing.T) {
	t.Parallel()
	direct, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, direct)
	unread := kvwatchtest.StartUnreadKeys(t, testnats.URL(t), bus.CIStateBucket)
	conn := testnats.Connect(t, unread.URL())
	t.Cleanup(conn.Close)
	writer := dispatchWriter(t, conn)
	const gone = 2*readDeletesPerListing + 1
	var asked []contracts.CIReadRequest
	keys := map[string]bool{}
	for i := range gone {
		h := head{"example-org", "example-repo", strconv.Itoa(100 + i), "5e1d0000000000000000000000000000000000" + strconv.Itoa(10+i)}
		asked = append(asked, askRead(t, s, h))
		keys[readKey(h.owner, h.repo, h.number, h.sha)] = true
	}
	requireReads(t, writer, "before their answers", asked...)
	for key := range keys {
		unread.Miss(key, -1)
	}
	for _, request := range asked {
		if err := writer.DoneReading(t.Context(), request); err != nil {
			t.Fatalf("delete an answered request: %v", err)
		}
	}

	var mu sync.Mutex
	tried := map[string]bool{}
	reads := 0
	unread.Before(func(key string, _ int) {
		mu.Lock()
		defer mu.Unlock()
		if keys[key] {
			tried[key] = true
			reads++
		}
	})
	for listing := 1; listing <= 3; listing++ {
		requireReads(t, writer, "after their answers")
		mu.Lock()
		if reads > readDeletesPerListing {
			t.Errorf("listing %d read %d answered keys, want at most %d", listing, reads, readDeletesPerListing)
		}
		reads = 0
		mu.Unlock()
	}
	mu.Lock()
	defer mu.Unlock()
	if len(tried) != gone {
		t.Fatalf("three listings tried %d of the %d answered keys, want each", len(tried), gone)
	}
}

type listedAsk struct {
	number   string
	revision uint64
}

type requestKind struct {
	name          string
	listsFromCopy bool
	ask           func(t *testing.T, s *Store, h head) listedAsk
	list          func(ctx context.Context, w *Writer) ([]listedAsk, error)
}

var requestKinds = []requestKind{
	{name: "read",
		ask: func(t *testing.T, s *Store, h head) listedAsk {
			t.Helper()
			return listedAsk{h.number, askRead(t, s, h).Revision}
		},
		list: func(ctx context.Context, w *Writer) ([]listedAsk, error) {
			requests, err := w.ReadRequests(ctx)
			var asks []listedAsk
			for _, request := range requests {
				asks = append(asks, listedAsk{request.Head.Number, request.Revision})
			}
			return asks, err
		}},
	{name: "verify", listsFromCopy: true,
		ask: func(t *testing.T, s *Store, h head) listedAsk {
			t.Helper()
			asked := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
			revision, err := s.requestVerify(t.Context(), asked, 1, "claim-"+h.number)
			if err != nil {
				t.Fatalf("write the verify request of %s: %v", h.key(), err)
			}
			return listedAsk{h.number, revision}
		},
		list: func(ctx context.Context, w *Writer) ([]listedAsk, error) {
			requests, err := w.VerifyRequests(ctx)
			var asks []listedAsk
			for _, request := range requests {
				asks = append(asks, listedAsk{request.Head.Number, request.Revision})
			}
			return asks, err
		}},
}

func reconnectingConn(t *testing.T, uri string) *natsgo.Conn {
	t.Helper()
	conn, err := natsgo.Connect(uri, natsgo.MaxReconnects(-1), natsgo.ReconnectWait(50*time.Millisecond))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func (k requestKind) untilListed(t *testing.T, writer *Writer, when string) []listedAsk {
	t.Helper()
	ctx := testwait.Context(t)
	return testwait.Until(t, "a listing of the "+k.name+" requests with no error "+when, func() ([]listedAsk, bool) {
		listed, err := k.list(ctx, writer)
		return listed, err == nil
	})
}

func TestARequestAtARevisionGivenOutAgainIsListed(t *testing.T) {
	t.Parallel()
	for _, kind := range requestKinds {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			server, uri := testnats.Start(t)
			ciBucketOn(t, testnats.Connect(t, uri))
			kept := t.TempDir()
			server.Stop(t)
			if err := os.CopyFS(kept, os.DirFS(server.StoreDir())); err != nil {
				t.Fatalf("keep the store as it is before the requests: %v", err)
			}
			server.Start(t)
			conn := reconnectingConn(t, uri)
			writer := dispatchWriter(t, conn)
			before := openStore(t, testnats.Connect(t, uri))
			asked := head{"example-org", "example-repo", "74", "5e1d000000000000000000000000000000000074"}
			lost := []listedAsk{
				kind.ask(t, before, head{"example-org", "example-repo", "73", "5e1d000000000000000000000000000000000073"}),
				kind.ask(t, before, asked),
			}
			if listed := kind.untilListed(t, writer, "before the crash"); !slices.Equal(listed, lost) {
				t.Fatalf("the listing before the crash answered %+v, want %+v", listed, lost)
			}

			server.Stop(t)
			if err := os.RemoveAll(server.StoreDir()); err != nil {
				t.Fatalf("lose the requests: %v", err)
			}
			if err := os.CopyFS(server.StoreDir(), os.DirFS(kept)); err != nil {
				t.Fatalf("lose the requests: %v", err)
			}
			server.Start(t)
			after := openStore(t, testnats.Connect(t, uri))
			want := []listedAsk{
				kind.ask(t, after, asked),
				kind.ask(t, after, head{"example-org", "example-repo", "75", "5e1d000000000000000000000000000000000075"}),
			}
			if want[0].revision >= lost[1].revision || want[1].revision != lost[1].revision {
				t.Fatalf("control: the requests after the crash have revisions %d and %d and the last one before it %d, want the numbers given out again", want[0].revision, want[1].revision, lost[1].revision)
			}
			if kind.listsFromCopy {
				testwait.Eventually(t, "the writer's reconnect", func() bool { return conn.Stats().Reconnects > 0 && conn.IsConnected() })
			}
			if listed := kind.untilListed(t, writer, "after the crash"); !slices.Equal(listed, want) {
				t.Fatalf("the first listing after the crash answered %+v, want the requests that the bucket holds, %+v", listed, want)
			}
		})
	}
}

func TestReconnectsInQuickSuccessionMakeOneNewWatchOfEachKind(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	direct := testnats.Connect(t, uri)
	ciBucketOn(t, direct)
	s := openStore(t, direct)
	conn := reconnectingConn(t, uri)
	writer := dispatchWriter(t, conn)
	h := head{"example-org", "example-repo", "76", "5e1d000000000000000000000000000000000076"}
	for _, kind := range requestKinds {
		kind.ask(t, s, h)
		kind.untilListed(t, writer, "before the reconnects")
	}
	creates := testnats.FollowConsumerCreates(t, direct, "KV_"+bus.CIStateBucket)
	for i := range uint64(2) {
		if err := conn.ForceReconnect(); err != nil {
			t.Fatalf("drop the connection: %v", err)
		}
		testwait.Eventually(t, "the client's next reconnect", func() bool { return conn.Stats().Reconnects > i && conn.IsConnected() })
	}

	for range 3 {
		for _, kind := range requestKinds {
			if listed := kind.untilListed(t, writer, "after the reconnects"); len(listed) != 1 || listed[0].number != h.number {
				t.Fatalf("a listing of the %s requests after the reconnects answered %+v, want the request of #%s", kind.name, listed, h.number)
			}
		}
	}
	made := map[string]int{}
	for _, create := range creates.Take(t) {
		if create.DeliverPolicy == "last_per_subject" {
			made[create.FilterSubject]++
		}
	}
	for _, keys := range []string{verifyRequestKeys, readRequestKeys} {
		if got := made["$KV."+bus.CIStateBucket+"."+keys]; got != 1 {
			t.Errorf("three listings after two reconnects made %d new watches of %s, want one", got, keys)
		}
	}
}
