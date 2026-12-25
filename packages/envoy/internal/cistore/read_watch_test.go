package cistore

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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
	writer := dispatchWriter(t, conn, WithWriterBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
		counted.KeyValue = kv.WatchHandle()
		return bus.NewKeyValue(kv.Legacy(), counted, kv.Streams())
	}))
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

	second := askRead(t, s, head{"example-org", "example-repo", "62", "5e1d000000000000000000000000000000000062"})
	if err := writer.DoneReading(t.Context(), first.Head, first.Revision); err != nil {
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
	if err := next.DoneReading(t.Context(), first.Head, first.Revision); err != nil {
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
