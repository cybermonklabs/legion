package censusstate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// manualClock is a store clock (withNow) that moves only when the test sets it, so a grace is
// passed by the test's step, never by how long the steps before it took.
type manualClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *manualClock) Set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

// newStore is a store on conn that logs to logs, with options after the test's own, opened and
// stopped when the test ends; it does not wait for the watcher's read.
func newStore(t *testing.T, conn *natsgo.Conn, logs *logtest.Buffer, options ...Option) *Store {
	t.Helper()
	s, err := New(conn, append([]Option{WithLogger(slog.New(slog.NewJSONHandler(logs, nil)))}, options...)...)
	if err != nil {
		t.Fatalf("build the census store: %v", err)
	}
	t.Cleanup(s.StopWatch)
	s.Open(testwait.Context(t))
	return s
}

// openStore is newStore once its watcher has read the bucket and its snapshot may be served.
func openStore(t *testing.T, conn *natsgo.Conn, options ...Option) *Store {
	t.Helper()
	s := newStore(t, conn, &logtest.Buffer{}, options...)
	awaitServed(t, s, "the store's first read of its bucket", func(Snapshot) bool { return true })
	return s
}

// awaitServed waits until s serves a snapshot holds takes, and returns it.
func awaitServed(t *testing.T, s *Store, what string, holds func(Snapshot) bool) Snapshot {
	t.Helper()
	return testwait.Until(t, what, func() (Snapshot, bool) {
		snapshot, ok := s.Snapshot()
		return snapshot, ok && holds(snapshot)
	})
}

// servesFrontier is a snapshot predicate: the census record of nonce.
func servesFrontier(nonce string) func(Snapshot) bool {
	return func(snapshot Snapshot) bool { return snapshot.Frontier != nil && snapshot.Frontier.Nonce == nonce }
}

// rawBucket is the census bucket through a handle of the test's own on conn, which no store's copy
// answers.
func rawBucket(t *testing.T, conn *natsgo.Conn) natsgo.KeyValue {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.CensusBucket)
	if err != nil {
		t.Fatalf("open the census bucket: %v", err)
	}
	return kv
}

// readFrontier reads the census record from the leader, failing the test on an error.
func readFrontier(t *testing.T, s *Store) FrontierRead {
	t.Helper()
	read, err := s.ReadFrontier(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the census record: %v", err)
	}
	return read
}

// startBaseline writes a new count's record over the read s makes now, which must find none, and
// requires it committed.
func startBaseline(t *testing.T, s *Store, baseline Baseline) FrontierCommit {
	t.Helper()
	commit, err := s.StartBaseline(testwait.Context(t), readFrontier(t, s), baseline)
	if err != nil || !commit.Committed {
		t.Fatalf("start a baseline = %+v, %v, want it committed", commit, err)
	}
	return commit
}

// commitFrontier writes update over the record s reads now, and requires it committed.
func commitFrontier(t *testing.T, s *Store, update FrontierUpdate) FrontierCommit {
	t.Helper()
	commit, err := s.CommitFrontier(testwait.Context(t), readFrontier(t, s), update)
	if err != nil || !commit.Committed {
		t.Fatalf("commit %+v = %+v, %v, want it committed", update, commit, err)
	}
	return commit
}

// storedFrontier is the census record the bucket holds, read through a handle of the test's own.
func storedFrontier(t *testing.T, kv natsgo.KeyValue) (Frontier, uint64) {
	t.Helper()
	entry, err := kv.Get(FrontierKey)
	if err != nil {
		t.Fatalf("read %s from the bucket: %v", FrontierKey, err)
	}
	record, err := decodeFrontier(entry.Value())
	if err != nil {
		t.Fatalf("decode the stored %s: %v", FrontierKey, err)
	}
	return record, entry.Revision()
}

// useKV moves s onto a handle of its bucket whose legacy calls wrap answers, as a connection that
// loses an answer does, with a watcher of its own over the same bucket: the store's handle is its
// watcher's, so every read and write goes through wrap from here on. A write sent under its
// caller's context goes through the handle's jetstream handle (bus.KeyValue.UpdateWithin, as the
// floor's head is), so a wrapper with a jetstream twin (kvchunktest.HeadFailing.Watching) has the
// twin installed there too. The replaced watcher is ended first.
func useKV(t *testing.T, s *Store, wrap func(natsgo.KeyValue) natsgo.KeyValue) {
	t.Helper()
	old := s.watch()
	kv := old.KV()
	old.End(testwait.Context(t))
	legacy := wrap(kv.Legacy())
	watch := kv.WatchHandle()
	if twin, ok := legacy.(interface {
		Watching(inner jetstream.KeyValue) jetstream.KeyValue
	}); ok {
		watch = twin.Watching(watch)
	}
	wrapped := bus.NewKeyValue(legacy, watch, kv.Streams())
	s.openMu.Lock()
	s.watcher = kvwatch.New(storeName, wrapped, cache{s}, kvwatch.WithLogger(s.log))
	s.watcher.Start()
	s.openMu.Unlock()
	awaitServed(t, s, "the read of the store's moved watcher", func(Snapshot) bool { return true })
}

// scraped is the registry's exposition text.
func scraped(t *testing.T, r *metrics.Registry) string {
	t.Helper()
	return string(r.Text(UncountedSeries, BaselineSequenceSeries, BaselineTimestampSeries))
}

// censusSamples is each census sample line a scrape wrote, by its series.
func censusSamples(text string) map[string]string {
	read := map[string]string{}
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			series, value, _ := strings.Cut(line, " ")
			read[series] = value
		}
	}
	return read
}

// samplesOf is the census samples record serves.
func samplesOf(record Frontier) map[string]string {
	return map[string]string{
		UncountedSeries:         fmt.Sprint(record.Uncounted),
		BaselineSequenceSeries:  fmt.Sprint(record.BaselineSequence),
		BaselineTimestampSeries: fmt.Sprintf("%g", float64(record.BaselineWrittenAt.UnixNano())/1e9),
	}
}

// censusGrant is the census bucket's calls a listener holds (natsgrant.Census) with JetStream's
// account info, which a bucket's create asks first, less the subjects drop names.
func censusGrant(drop ...string) []string {
	var grant []string
	for _, subject := range append([]string{"$JS.API.INFO"}, natsgrant.Census()...) {
		if !slices.Contains(drop, subject) {
			grant = append(grant, subject)
		}
	}
	return grant
}

// A store whose NATS user may not open the bucket opens all the same, within one attempt's wait,
// and serves nothing; it reads and writes nothing (ErrNotOpen) and says so once. When the grant
// arrives an attempt of its own opens the bucket with no restart, calls WithOpened's function once,
// and serves the bucket once its watcher has read it. A disconnect stops it serving until a move
// reads the bucket again (Rewatch); a stop ends the repair, and an end of the watch at the drain
// ends its watcher (EndWatch), after which the store attempts nothing more.
func TestTheStoreOpensItsDeniedBucketOnceTheGrantArrivesAndEndsAtTheDrain(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "nothing.this.store.uses")
	conn, err := testnats.ConnectSeed(t, grant.URL, seed)
	if err != nil {
		t.Fatalf("connect as the user whose grant does not carry the bucket: %v", err)
	}
	t.Cleanup(conn.Close)
	logs := &logtest.Buffer{}
	var opened atomic.Int32
	started := time.Now()
	s := newStore(t, conn, logs, WithOpenWait(time.Second), WithOpened(func() { opened.Add(1) }), withRetry(100*time.Millisecond, 500*time.Millisecond))
	if took := time.Since(started); took > 4*time.Second {
		t.Fatalf("the open over a bucket the user may not open took %s, want it bounded by one attempt's wait", took)
	}
	if s.Opened() {
		t.Fatal("the store reports its bucket open over a grant that does not carry it")
	}
	if snapshot, ok := s.Snapshot(); ok {
		t.Fatalf("the store serves %+v over a bucket it may not open, want nothing", snapshot)
	}
	if _, err := s.ReadFrontier(testwait.Context(t)); !errors.Is(err, ErrNotOpen) {
		t.Fatalf("ReadFrontier over a bucket that is not open = %v, want ErrNotOpen", err)
	}
	if warnings := strings.Count(logs.String(), `"level":"WARN"`); warnings != 1 {
		t.Fatalf("the store logged %d WARN lines over a bucket it may not open, want the one naming it:\n%s", warnings, logs.String())
	}

	grant.Grant(t, censusGrant()...)
	awaitServed(t, s, "the store to open its bucket by an attempt of its own once the grant arrived", func(Snapshot) bool { return true })
	logtest.AwaitLogged(t, logs, "the store's line that it opened its bucket", "the census bucket is open")
	if n := opened.Load(); n != 1 {
		t.Fatalf("WithOpened's function ran %d times at the bucket's open, want once", n)
	}
	commit := startBaseline(t, s, Baseline{Stream: "stream-granted", Sequence: 1})
	awaitServed(t, s, "the record written once the grant arrived", servesFrontier(commit.Record.Nonce))

	s.Disconnected()
	if snapshot, ok := s.Snapshot(); ok {
		t.Fatalf("the store serves %+v from a copy that stopped following its bucket, want nothing", snapshot)
	}
	if err := s.Rewatch(testwait.Context(t), conn); err != nil {
		t.Fatalf("move the store to the recovered connection: %v", err)
	}
	awaitServed(t, s, "the record once the move read the bucket again", servesFrontier(commit.Record.Nonce))

	s.StopWatch()
	if snapshot, ok := s.Snapshot(); ok {
		t.Fatalf("a stopped store serves %+v, want nothing", snapshot)
	}
	end, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.EndWatch(end)
	logtest.AwaitLogged(t, logs, "the watcher's end at the drain", storeName+" watcher ended")
	if err := s.Rewatch(testwait.Context(t), conn); err != nil {
		t.Fatalf("a move after the stop answered %v, want nothing done", err)
	}
	if n := opened.Load(); n != 1 {
		t.Fatalf("WithOpened's function ran %d times, want the one open", n)
	}
}

// A read or a write that finds the bucket gone under a running store opens it again with the
// store's bounded open, which creates it as the store creates it (file storage, one entry of
// history, no maximum age): the commit at the lost incarnation's revision finds no record there,
// and from the moment the commit answers the store serves nothing of the lost incarnation - no U,
// no baseline - and no record at all until one exists in the new bucket.
func TestTheStoreOpensTheBucketAgainWhenItIsGone(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	var opened atomic.Int32
	s := openStore(t, conn, WithOpened(func() { opened.Add(1) }))
	registry := metrics.New()
	s.RegisterCensusSeries(registry)
	lost := startBaseline(t, s, Baseline{Stream: "stream-lost", Sequence: 10, Frontier: 9})
	awaitServed(t, s, "the lost incarnation's record", servesFrontier(lost.Record.Nonce))
	read := readFrontier(t, s)
	if got := censusSamples(scraped(t, registry)); fmt.Sprint(got) != fmt.Sprint(samplesOf(lost.Record)) {
		t.Fatalf("the scrape before the loss read %v, want the record's %v", got, samplesOf(lost.Record))
	}

	admin := testnats.Connect(t, url)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteKeyValue(bus.CensusBucket); err != nil {
		t.Fatalf("delete the census bucket under the store: %v", err)
	}

	commit, err := s.CommitFrontier(testwait.Context(t), read, FrontierUpdate{Frontier: 12, Uncounted: 1})
	if err != nil {
		t.Fatalf("a commit over the lost incarnation answered %v, want a refusal finding no record", err)
	}
	if commit.Committed || commit.Current.Record != nil || commit.Current.Revision != 0 {
		t.Fatalf("the commit over the lost incarnation = %+v, want it refused with no record at revision 0 in the new bucket", commit)
	}
	if commit.Current.Epoch == read.Epoch {
		t.Fatalf("the commit's read is of epoch %d, the lost incarnation's, want the new bucket's", commit.Current.Epoch)
	}
	if snapshot, ok := s.Snapshot(); ok && snapshot.Frontier != nil {
		t.Fatalf("the store serves %+v once the commit found the bucket gone, want no record of the lost incarnation", snapshot.Frontier)
	}
	if got := censusSamples(scraped(t, registry)); len(got) != 0 {
		t.Fatalf("the scrape after the loss read %v, want no census sample", got)
	}
	info, err := js.StreamInfo("KV_" + bus.CensusBucket)
	if err != nil {
		t.Fatalf("read the bucket the store created again: %v", err)
	}
	if config := info.Config; config.Storage != natsgo.FileStorage || config.MaxMsgsPerSubject != 1 || config.MaxAge != 0 || config.Replicas != 1 {
		t.Fatalf("the bucket created again is %+v, want file storage, one entry of history, no maximum age and one copy", config)
	}
	if n := opened.Load(); n != 2 {
		t.Fatalf("WithOpened's function ran %d times, want the first open and the open again", n)
	}

	snapshot := awaitServed(t, s, "the new bucket's first read", func(Snapshot) bool { return true })
	if snapshot.Frontier != nil || snapshot.Epoch == read.Epoch {
		t.Fatalf("the new bucket's snapshot is %+v, want no record, of a new epoch", snapshot)
	}
	fresh := startBaseline(t, s, Baseline{Stream: "stream-lost", Sequence: 30, Frontier: 30})
	awaitServed(t, s, "the new count's record in the new bucket", servesFrontier(fresh.Record.Nonce))
	if got := censusSamples(scraped(t, registry)); fmt.Sprint(got) != fmt.Sprint(samplesOf(fresh.Record)) {
		t.Fatalf("the scrape of the new count read %v, want %v", got, samplesOf(fresh.Record))
	}
}

// A copy that reads a recreated bucket keeps the old incarnation's record until its read's sweep
// (kvwatch.Copy.BeginRead keeps entries), and the store publishes none of it: while the new read
// is held at its first entry, the copy still holds the old record and no snapshot serves it, and
// the scrape writes no census sample. Once the read completes the store serves the new bucket's
// record alone, and a commit at a read of the old incarnation is refused unsent and answers the new
// one's.
func TestARecreatedCheckpointBucketCannotPublishAnOldEpochSnapshot(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	held, release := make(chan struct{}), make(chan struct{})
	var holding atomic.Bool
	s := openStore(t, conn, withWatch(kvwatch.WithBeforeApply(func(read kvwatch.Read) {
		if read.Recreated && holding.CompareAndSwap(false, true) {
			close(held)
			<-release
		}
	})))
	registry := metrics.New()
	s.RegisterCensusSeries(registry)
	old := startBaseline(t, s, Baseline{Stream: "stream-old", Sequence: 3, Frontier: 2})
	before := awaitServed(t, s, "the old incarnation's record", servesFrontier(old.Record.Nonce))
	oldRead := readFrontier(t, s)

	admin := testnats.Connect(t, url)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteKeyValue(bus.CensusBucket); err != nil {
		t.Fatalf("delete the census bucket: %v", err)
	}
	recreated := testnats.RecreateKeyValue(t, js, bucketConfig(1))
	newer := Frontier{Stream: "stream-new", BaselineSequence: 50, BaselineWrittenAt: time.Now().UTC(), Frontier: 50, Uncounted: 4, Nonce: newNonce()}
	value, err := encodeFrontier(newer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := recreated.Update(FrontierKey, value, 0); err != nil {
		t.Fatalf("write the new incarnation's record: %v", err)
	}

	testwait.Receive(t, "the store's read of the recreated bucket to hold at its first entry", held)
	s.mu.RLock()
	kept, ok := s.records.Get(FrontierKey)
	published := s.published.Load()
	s.mu.RUnlock()
	if !ok || kept.frontier == nil || kept.frontier.Nonce != old.Record.Nonce {
		t.Fatalf("the copy holds %+v while the new read is held, want the old record it keeps until the sweep; this row says nothing otherwise", kept)
	}
	if published.Frontier != nil {
		t.Fatalf("the store published %+v, a record of epoch %d, as the snapshot of epoch %d", published.Frontier, before.Epoch, published.Epoch)
	}
	if snapshot, ok := s.Snapshot(); ok {
		t.Fatalf("the store serves %+v while it reads the recreated bucket, want nothing", snapshot)
	}
	if got := censusSamples(scraped(t, registry)); len(got) != 0 {
		t.Fatalf("the scrape while the recreated bucket is read wrote %v, want no census sample", got)
	}
	close(release)

	after := awaitServed(t, s, "the new incarnation's record", servesFrontier(newer.Nonce))
	if after.Epoch == before.Epoch || !after.Bucket.After(before.Bucket) {
		t.Fatalf("the new incarnation's snapshot is of epoch %d and bucket %s, want a new epoch and a newer bucket than %d and %s", after.Epoch, after.Bucket, before.Epoch, before.Bucket)
	}
	if got := censusSamples(scraped(t, registry)); fmt.Sprint(got) != fmt.Sprint(samplesOf(newer)) {
		t.Fatalf("the scrape of the new incarnation read %v, want %v", got, samplesOf(newer))
	}
	commit, err := s.CommitFrontier(testwait.Context(t), oldRead, FrontierUpdate{Frontier: 5})
	if err != nil || commit.Committed || commit.Current.Record == nil || commit.Current.Record.Nonce != newer.Nonce {
		t.Fatalf("a commit at the old incarnation's read = %+v, %v, want it refused, answering the new record", commit, err)
	}
	if stored, _ := storedFrontier(t, recreated); stored.Nonce != newer.Nonce {
		t.Fatalf("the bucket holds %+v after the refused commit, want the new incarnation's record", stored)
	}
}
