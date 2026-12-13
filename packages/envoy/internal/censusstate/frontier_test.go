package censusstate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A new baseline records the writer's real UTC wall-clock time, read just before its write, and
// the baseline sequence the census gave it; every ordinary commit after it keeps the stream, the
// baseline sequence and the baseline's write time exactly as the first record wrote them, under a
// nonce of its own, while F, the awaited list and U move. A commit that would move F or U back,
// one over no record and a baseline over a record are refused before anything is sent.
func TestNormalFrontierCommitsKeepTheBaselineIdentity(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	s := openStore(t, conn)
	kv := rawBucket(t, conn)

	none := readFrontier(t, s)
	if _, err := s.CommitFrontier(testwait.Context(t), none, FrontierUpdate{Frontier: 1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an ordinary commit over no record answered %v, want ErrInvalid", err)
	}
	before := time.Now().UTC()
	first, err := s.StartBaseline(testwait.Context(t), none, Baseline{Stream: "stream-a", Sequence: 7, Frontier: 6})
	after := time.Now().UTC()
	if err != nil || !first.Committed {
		t.Fatalf("start the baseline = %+v, %v", first, err)
	}
	written := first.Record.BaselineWrittenAt
	if written.Before(before) || written.After(after) || written.Location() != time.UTC {
		t.Fatalf("the baseline was written at %s, want the wall clock's UTC time between %s and %s", written, before, after)
	}
	if stored, revision := storedFrontier(t, kv); revision != first.Revision || stored.Nonce != first.Record.Nonce || !stored.BaselineWrittenAt.Equal(written) || stored.BaselineSequence != 7 {
		t.Fatalf("the bucket holds %+v at revision %d, want the committed baseline %+v at %d", stored, revision, first.Record, first.Revision)
	}
	if _, err := s.StartBaseline(testwait.Context(t), readFrontier(t, s), Baseline{Stream: "stream-a", Sequence: 8, Frontier: 8}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a baseline over a record answered %v, want ErrInvalid", err)
	}

	nonces := map[string]bool{first.Record.Nonce: true}
	revision := first.Revision
	for _, update := range []FrontierUpdate{
		{Frontier: 10, Awaited: []uint64{8, 9}, Uncounted: 1},
		{Frontier: 10, Awaited: []uint64{9}, Uncounted: 1},
		{Frontier: 25, Uncounted: 4},
	} {
		commit := commitFrontier(t, s, update)
		got := commit.Record
		if got.Stream != "stream-a" || got.BaselineSequence != 7 || !got.BaselineWrittenAt.Equal(written) {
			t.Fatalf("commit %+v wrote stream %q, baseline %d at %s, want the first record's stream-a, 7 at %s",
				update, got.Stream, got.BaselineSequence, got.BaselineWrittenAt, written)
		}
		if got.Frontier != update.Frontier || fmt.Sprint(got.Awaited) != fmt.Sprint(update.Awaited) || got.Uncounted != update.Uncounted {
			t.Fatalf("commit %+v wrote %+v", update, got)
		}
		if nonces[got.Nonce] || commit.Revision <= revision {
			t.Fatalf("commit %+v wrote nonce %q at revision %d, want a new nonce past revision %d", update, got.Nonce, commit.Revision, revision)
		}
		nonces[got.Nonce], revision = true, commit.Revision
		if stored, _ := storedFrontier(t, kv); !stored.BaselineWrittenAt.Equal(written) || stored.Nonce != got.Nonce {
			t.Fatalf("the bucket holds %+v, want commit %+v with the first baseline's write time", stored, got)
		}
	}

	read := readFrontier(t, s)
	for _, backwards := range []FrontierUpdate{{Frontier: 24, Uncounted: 4}, {Frontier: 25, Uncounted: 3}} {
		if _, err := s.CommitFrontier(testwait.Context(t), read, backwards); !errors.Is(err, ErrInvalid) {
			t.Fatalf("commit %+v, which moves back, answered %v, want ErrInvalid", backwards, err)
		}
	}
	if _, err := s.CommitFrontier(testwait.Context(t), read, FrontierUpdate{Frontier: 25, Uncounted: 4, Awaited: []uint64{26}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a commit awaiting a sequence past F answered %v, want ErrInvalid", err)
	}
	if _, stored := storedFrontier(t, kv); stored != revision {
		t.Fatalf("the refused commits moved the record to revision %d, want it left at %d", stored, revision)
	}
}

// A scrape writes U, the baseline's sequence and the baseline's write time from one snapshot of
// one committed record, while commits of U under one baseline and a new count's baseline land
// beside it: every scrape's three samples are those of one committed record, never U of one record
// with another's baseline, and none at all while the copy holds no record - before the first and
// once a delete removed it - never a made-up 0. Each scrape's reading is kept and judged once the
// commits are done, against every record that committed.
func TestTheCensusSnapshotServesItsCommittedBaselineAndUncountedTogether(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	s := openStore(t, conn)
	registry := metrics.New()
	s.RegisterCensusSeries(registry)
	text := scraped(t, registry)
	for _, series := range []string{UncountedSeries, BaselineSequenceSeries, BaselineTimestampSeries} {
		if !strings.Contains(text, "# TYPE "+series+" ") {
			t.Fatalf("the scrape names no %s:\n%s", series, text)
		}
	}
	if got := censusSamples(text); len(got) != 0 {
		t.Fatalf("the scrape before any record wrote %v, want no sample", got)
	}

	var (
		mu       sync.Mutex
		readings = map[string]bool{}
		stop     atomic.Bool
		scrapers sync.WaitGroup
	)
	for range 3 {
		scrapers.Add(1)
		go func() {
			defer scrapers.Done()
			for !stop.Load() {
				if got := censusSamples(scraped(t, registry)); len(got) != 0 {
					mu.Lock()
					readings[fmt.Sprint(got)] = true
					mu.Unlock()
				}
			}
		}()
	}

	committed := map[string]bool{}
	commit := startBaseline(t, s, Baseline{Stream: "stream-a", Sequence: 5, Frontier: 4})
	committed[fmt.Sprint(samplesOf(commit.Record))] = true
	for u := uint64(1); u <= 20; u++ {
		commit = commitFrontier(t, s, FrontierUpdate{Frontier: 4 + u, Uncounted: u})
		committed[fmt.Sprint(samplesOf(commit.Record))] = true
	}
	awaitServed(t, s, "the last commit under the first baseline", servesFrontier(commit.Record.Nonce))

	kv := rawBucket(t, conn)
	if err := kv.Delete(FrontierKey); err != nil {
		t.Fatalf("delete the census record: %v", err)
	}
	awaitServed(t, s, "the copy to hold no record once the delete reached it", func(snapshot Snapshot) bool { return snapshot.Frontier == nil })
	if got := censusSamples(scraped(t, registry)); len(got) != 0 {
		t.Fatalf("the scrape of a copy that holds no record wrote %v, want no sample", got)
	}
	read := readFrontier(t, s)
	if read.Record != nil || read.Revision == 0 {
		t.Fatalf("the read after the delete found %+v, want the delete's marker and no record", read)
	}
	second, err := s.StartBaseline(testwait.Context(t), read, Baseline{Stream: "stream-a", Sequence: 90, Frontier: 90})
	if err != nil || !second.Committed {
		t.Fatalf("start the second baseline = %+v, %v", second, err)
	}
	committed[fmt.Sprint(samplesOf(second.Record))] = true
	awaitServed(t, s, "the second baseline", servesFrontier(second.Record.Nonce))
	stop.Store(true)
	scrapers.Wait()

	for reading := range readings {
		if !committed[reading] {
			t.Fatalf("a scrape wrote %s, which no committed record holds whole; the committed records' samples are %v", reading, committed)
		}
	}
	if got := censusSamples(scraped(t, registry)); fmt.Sprint(got) != fmt.Sprint(samplesOf(second.Record)) {
		t.Fatalf("the scrape of the new baseline read %v, want %v", got, samplesOf(second.Record))
	}
	t.Logf("the scrapes during the commits read %d distinct records of the %d committed", len(readings), len(committed))
}

// A commit at a revision another writer moved since its read is refused and writes nothing: the
// second listener's commit lands, the first's, at the revision both read, is answered with the
// record the leader holds now, the second's, and the bucket and both stores serve the second's
// record. The store never writes again over the newer revision itself.
func TestTheCensusFrontierCommitIsRefusedAtAMovedRevision(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	first := openStore(t, testnats.Connect(t, url))
	second := openStore(t, testnats.Connect(t, url))
	startBaseline(t, first, Baseline{Stream: "stream-a", Sequence: 1})
	firstRead, secondRead := readFrontier(t, first), readFrontier(t, second)
	if firstRead.Revision != secondRead.Revision {
		t.Fatalf("the two listeners read revisions %d and %d of one record", firstRead.Revision, secondRead.Revision)
	}

	landed, err := second.CommitFrontier(testwait.Context(t), secondRead, FrontierUpdate{Frontier: 30, Uncounted: 2})
	if err != nil || !landed.Committed {
		t.Fatalf("the second listener's commit = %+v, %v, want it landed", landed, err)
	}
	refused, err := first.CommitFrontier(testwait.Context(t), firstRead, FrontierUpdate{Frontier: 20, Uncounted: 1})
	if err != nil {
		t.Fatalf("the first listener's commit at the moved revision answered %v, want a refusal", err)
	}
	if refused.Committed || refused.Current.Revision != landed.Revision || refused.Current.Record == nil || refused.Current.Record.Nonce != landed.Record.Nonce {
		t.Fatalf("the commit at the moved revision = %+v, want it refused, answering the second listener's record at revision %d", refused, landed.Revision)
	}
	stored, revision := storedFrontier(t, rawBucket(t, testnats.Connect(t, url)))
	if revision != landed.Revision || stored.Nonce != landed.Record.Nonce {
		t.Fatalf("the bucket holds %+v at revision %d, want the second listener's at %d", stored, revision, landed.Revision)
	}
	for _, s := range []*Store{first, second} {
		awaitServed(t, s, "the second listener's record", servesFrontier(landed.Record.Nonce))
	}
}

// A write at revision 0 lands only where the key holds no entry at all: of two listeners that both
// read no record, the one that writes second is refused and answered the first's record; a write
// at revision 0 over a delete marker is refused too and answered the marker's revision with no
// record, as nats.go's Create would not be; and the baseline written at that marker's revision
// then replaces it.
func TestARecordWriteAtRevisionZeroIsRefusedWhereTheRecordExists(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	first := openStore(t, testnats.Connect(t, url))
	second := openStore(t, testnats.Connect(t, url))
	firstRead, secondRead := readFrontier(t, first), readFrontier(t, second)
	if firstRead.Revision != 0 || secondRead.Revision != 0 {
		t.Fatalf("the two listeners read revisions %d and %d of an empty bucket, want 0", firstRead.Revision, secondRead.Revision)
	}
	won, err := first.StartBaseline(testwait.Context(t), firstRead, Baseline{Stream: "stream-a", Sequence: 1})
	if err != nil || !won.Committed {
		t.Fatalf("the first start = %+v, %v, want it landed", won, err)
	}
	lost, err := second.StartBaseline(testwait.Context(t), secondRead, Baseline{Stream: "stream-a", Sequence: 2, Frontier: 1})
	if err != nil || lost.Committed || lost.Current.Record == nil || lost.Current.Record.Nonce != won.Record.Nonce {
		t.Fatalf("the second start at revision 0 = %+v, %v, want it refused, answering the first's record", lost, err)
	}

	kv := rawBucket(t, testnats.Connect(t, url))
	if err := kv.Delete(FrontierKey); err != nil {
		t.Fatalf("delete the record: %v", err)
	}
	overMarker, err := second.StartBaseline(testwait.Context(t), secondRead, Baseline{Stream: "stream-a", Sequence: 3, Frontier: 2})
	if err != nil || overMarker.Committed || overMarker.Current.Record != nil || overMarker.Current.Revision <= won.Revision {
		t.Fatalf("a start at revision 0 over the delete marker = %+v, %v, want it refused, answering the marker's revision and no record", overMarker, err)
	}
	replaced, err := second.StartBaseline(testwait.Context(t), overMarker.Current, Baseline{Stream: "stream-a", Sequence: 3, Frontier: 2})
	if err != nil || !replaced.Committed {
		t.Fatalf("a start at the marker's revision = %+v, %v, want it landed", replaced, err)
	}
	if stored, _ := storedFrontier(t, kv); stored.Nonce != replaced.Record.Nonce {
		t.Fatalf("the bucket holds %+v, want the start written at the marker's revision", stored)
	}
}

// answerLost is a bucket handle whose writes of FrontierKey land and answer as a connection that
// lost their answer does, while lose is set; land false writes nothing and answers the same, a
// write the server never stored. after, when set, runs once the write is made, before it answers.
// The store sends that write under its caller's context (bus.KeyValue.UpdateWithin), through the
// bucket's jetstream handle, so the fault is the handle's jetstream twin's (Watching), which useKV
// installs.
type answerLost struct {
	natsgo.KeyValue
	lose  atomic.Bool
	land  atomic.Bool
	after func()
}

func (kv *answerLost) Update(key string, value []byte, revision uint64) (uint64, error) {
	return kv.update(key, func() (uint64, error) { return kv.KeyValue.Update(key, value, revision) })
}

// update applies the same lost-answer fault to legacy and context-bound writes.
func (kv *answerLost) update(key string, write func() (uint64, error)) (uint64, error) {
	if key != FrontierKey || !kv.lose.Load() {
		return write()
	}
	if kv.land.Load() {
		if _, err := write(); err != nil {
			return 0, err
		}
	}
	if kv.after != nil {
		kv.after()
	}
	return 0, natsgo.ErrTimeout
}

// Watching wraps inner, the bucket's jetstream handle, so that its writes of FrontierKey lose
// their answers as the legacy handle's do.
func (kv *answerLost) Watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return answerLostJS{KeyValue: inner, lost: kv}
}

// answerLostJS is answerLost's jetstream twin.
type answerLostJS struct {
	jetstream.KeyValue
	lost *answerLost
}

func (j answerLostJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	return j.lost.update(key, func() (uint64, error) { return j.KeyValue.Update(ctx, key, value, revision) })
}

// A commit whose answer was lost is read back from the bucket's leader by its nonce. A baseline
// that landed is committed with the very record it wrote, its baseline's write time among it, and
// no new time; a commit that never landed is answered as not committed with the record the leader
// still holds; and a read back that does not answer leaves the commit unresolved (ErrUnresolved)
// with its candidate, which a later read resolves by its nonce, keeping its write time.
func TestAnUncertainFrontierCommitIsResolvedByItsNonce(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	s := openStore(t, conn)
	lost := &answerLost{}
	useKV(t, s, func(kv natsgo.KeyValue) natsgo.KeyValue { lost.KeyValue = kv; return lost })
	kv := rawBucket(t, conn)

	lost.lose.Store(true)
	lost.land.Store(true)
	baseline, err := s.StartBaseline(testwait.Context(t), readFrontier(t, s), Baseline{Stream: "stream-a", Sequence: 4, Frontier: 3})
	if err != nil || !baseline.Committed {
		t.Fatalf("a baseline that landed with its answer lost = %+v, %v, want it committed by its nonce", baseline, err)
	}
	stored, revision := storedFrontier(t, kv)
	if baseline.Revision != revision || stored.Nonce != baseline.Record.Nonce || !stored.BaselineWrittenAt.Equal(baseline.Record.BaselineWrittenAt) {
		t.Fatalf("the resolved baseline is %+v at %d, want the stored %+v at %d, its write time unchanged", baseline.Record, baseline.Revision, stored, revision)
	}
	awaitServed(t, s, "the resolved baseline", servesFrontier(baseline.Record.Nonce))

	lost.land.Store(false)
	notLanded, err := s.CommitFrontier(testwait.Context(t), readFrontier(t, s), FrontierUpdate{Frontier: 9, Uncounted: 2})
	if err != nil || notLanded.Committed || notLanded.Current.Record == nil || notLanded.Current.Record.Nonce != baseline.Record.Nonce {
		t.Fatalf("a commit that never landed = %+v, %v, want it not committed, answering the baseline the leader holds", notLanded, err)
	}

	// The answer is lost and the commit's own context ends with it, so the read back cannot
	// answer: the commit is unresolved, and its candidate is resolved by a later read.
	if err := kv.Delete(FrontierKey); err != nil {
		t.Fatal(err)
	}
	marker := readFrontier(t, s)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	lost.land.Store(true)
	lost.after = cancel
	unresolved, err := s.StartBaseline(ctx, marker, Baseline{Stream: "stream-a", Sequence: 40, Frontier: 40})
	if !errors.Is(err, ErrUnresolved) || unresolved.Committed {
		t.Fatalf("a commit whose read back could not answer = %+v, %v, want it unresolved", unresolved, err)
	}
	written := unresolved.Record.BaselineWrittenAt
	lost.after = nil
	resolved, err := s.ResolveFrontier(testwait.Context(t), unresolved.Record)
	if err != nil || !resolved.Committed || resolved.Record.Nonce != unresolved.Record.Nonce || !resolved.Record.BaselineWrittenAt.Equal(written) {
		t.Fatalf("the later read of the unresolved commit = %+v, %v, want it committed with its candidate's write time %s", resolved, err, written)
	}
	if stored, _ := storedFrontier(t, kv); !stored.BaselineWrittenAt.Equal(written) {
		t.Fatalf("the bucket holds the baseline written at %s, want the candidate's %s", stored.BaselineWrittenAt, written)
	}
}

// A value under the census record's key that is no record of its format is never read as zero or
// as no record: one naming another key, and one that does not parse, are ErrMalformed with the
// revision a new count may replace them at, and one of a later format is ErrUnsupportedVersion,
// over which no commit writes. The copy serves none of them and the scrape writes no sample.
func TestACensusRecordOfAnotherKeyOrFormatIsNeverReadAsZero(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	s := openStore(t, conn)
	registry := metrics.New()
	s.RegisterCensusSeries(registry)
	kv := rawBucket(t, conn)
	good := startBaseline(t, s, Baseline{Stream: "stream-a", Sequence: 1})
	awaitServed(t, s, "the good record", servesFrontier(good.Record.Nonce))

	wrongKey := fmt.Sprintf(`{"version":1,"key":"floor-v1","stream":"stream-a","nonce":%q,"baseline_sequence":1,"baseline_written_at":"2026-01-01T00:00:00Z","frontier":0,"awaited":[],"uncounted":9}`, newNonce())
	for _, value := range []struct{ what, value string }{
		{"a record naming another key", wrongKey},
		{"a value that does not parse", `{"version":1,"key":"census/frontier","uncounted":`},
		{"a record with a field this format does not name", fmt.Sprintf(`{"version":1,"key":"census/frontier","stream":"s","nonce":%q,"baseline_sequence":1,"baseline_written_at":"2026-01-01T00:00:00Z","frontier":0,"awaited":[],"uncounted":9,"extra":1}`, newNonce())},
	} {
		revision, err := kv.Put(FrontierKey, []byte(value.value))
		if err != nil {
			t.Fatal(err)
		}
		read, err := s.ReadFrontier(testwait.Context(t))
		if !errors.Is(err, ErrMalformed) || read.Record != nil || read.Revision != revision {
			t.Fatalf("a read of %s = %+v, %v, want ErrMalformed at revision %d with no record", value.what, read, err, revision)
		}
		awaitServed(t, s, "the copy to serve no record of "+value.what, func(snapshot Snapshot) bool { return snapshot.Frontier == nil })
		if got := censusSamples(scraped(t, registry)); len(got) != 0 {
			t.Fatalf("the scrape over %s wrote %v, want no sample", value.what, got)
		}
		if value.what == "a record naming another key" {
			replaced, err := s.StartBaseline(testwait.Context(t), read, Baseline{Stream: "stream-a", Sequence: 2, Frontier: 1})
			if err != nil || !replaced.Committed {
				t.Fatalf("a new count over %s = %+v, %v, want it landed at the read's revision", value.what, replaced, err)
			}
		}
	}

	later := fmt.Sprintf(`{"version":2,"key":"census/frontier","stream":"stream-a","nonce":%q,"uncounted":7,"frames":[]}`, newNonce())
	if _, err := kv.Put(FrontierKey, []byte(later)); err != nil {
		t.Fatal(err)
	}
	read, err := s.ReadFrontier(testwait.Context(t))
	if !errors.Is(err, ErrUnsupportedVersion) || read.Record != nil {
		t.Fatalf("a read of a later format's record = %+v, %v, want ErrUnsupportedVersion and no record", read, err)
	}
	if _, err := s.StartBaseline(testwait.Context(t), read, Baseline{Stream: "stream-a", Sequence: 3}); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("a new count over a later format's record answered %v, want ErrUnsupportedVersion", err)
	}
	awaitServed(t, s, "the copy to serve no record of a later format", func(snapshot Snapshot) bool { return snapshot.Frontier == nil })
	if got := censusSamples(scraped(t, registry)); len(got) != 0 {
		t.Fatalf("the scrape over a later format's record wrote %v, want no sample", got)
	}
}
