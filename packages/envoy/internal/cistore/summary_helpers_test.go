package cistore

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

// recordRunsKey is the key of recordRunsHead's record.
var recordRunsKey = Key(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)

// stampFake is the fake clock a row's stores stamp on (stampsOn), standing until the row moves
// it. Each pass of the row runs at a moment of it, so a claim's window and a record's debounce are
// judged on moments the row sets, never the wall clock's, and a row that needs one of them past
// moves the fake past it rather than shortening it.
func stampFake() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC))
}

// openStampingStore is openStore with an hour's TTL, stamping on fake (stampsOn).
func openStampingStore(t *testing.T, conn *natsgo.Conn, fake *clocktest.Fake) *Store {
	t.Helper()
	return openStore(t, conn, WithTTL(time.Hour), WithClock(stampsOn(t, fake)))
}

// readyHead records one finished check of recordRunsHead through s and waits until every store
// given holds it in its cache, so a summary pass of any of them finds the head ready.
func readyHead(t *testing.T, s *Store, caches ...*Store) {
	t.Helper()
	if err := s.Record(context.Background(), recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")); err != nil {
		t.Fatalf("record: %v", err)
	}
	for _, cache := range append([]*Store{s}, caches...) {
		waitCacheChecks(t, cache, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, 1)
	}
}

// waitHeadCached waits until each store's cached record of recordRunsHead is one done holds of.
// The give-up names the record the cache held last, or the zero State when it held none.
func waitHeadCached(t *testing.T, done func(State) bool, caches ...*Store) {
	t.Helper()
	for _, cache := range caches {
		testwait.Until(t, "the store's cache to hold the record of the head wanted", func() (State, bool) {
			st, ok := cache.cachedState(recordRunsKey)
			return st, ok && done(st)
		})
	}
}

// List returns the records the copy holds a row of, each as the bucket stored it at the revision
// its row was made from (cachedState), sorted by key. A row whose revision a later write has
// replaced is left out until the copy takes that write. Only tests list the cache: the summary
// loop reads a row at a time, through the change feed (attachSummary).
func (s *Store) List() []State {
	s.mu.RLock()
	keys := make([]string, 0, s.cache.Len())
	for key := range s.cache.All() {
		keys = append(keys, key)
	}
	s.mu.RUnlock()
	sort.Strings(keys)
	out := make([]State, 0, len(keys))
	for _, key := range keys {
		if st, ok := s.cachedState(key); ok {
			out = append(out, st)
		}
	}
	return out
}

// cachedState is key's record as the bucket stored it at the revision of the row the copy holds
// (cachedRecord, storedAt), and whether the copy holds a row of key whose record the bucket still
// has: the copy keeps no record whole, so a test that reads what the cache holds reads the record
// its row was made from. A test that reads the row alone, with no read of the bucket, takes cached.
func (s *Store) cachedState(key string) (State, bool) {
	row, ok := s.cached(key)
	if !ok {
		return State{}, false
	}
	st, err := s.storedAt(key, row.Revision)
	if err != nil {
		return State{}, false
	}
	return st, true
}

// cacheStateLocked puts state in the copy at revision as a delivered record does (ciCache.Apply),
// and marks the key changed for the summary loop when it moves the copy on: the benchmarks seed
// and change a cache with no KV write. Callers hold s.mu.
func (s *Store) cacheStateLocked(key string, state State, revision uint64) {
	value, err := json.Marshal(state)
	if err != nil {
		panic("cistore: encode a benchmark state: " + err.Error())
	}
	moved := s.movedLocked(0, key, revision)
	if err := s.cache.Delivered(kvwatch.Entry{Key: key, Value: value, Revision: revision}); err != nil {
		panic("cistore: deliver a benchmark state: " + err.Error())
	}
	if moved {
		s.markChangedLocked(key)
	}
}

// testSummarizers holds the summarizer testSummarizer returns for each store, attached to the
// store at its first use and forgotten when the test that opened the store ends
// (forgetTestSummarizer).
var testSummarizers = struct {
	sync.Mutex
	byStore map[*Store]*summarizer
}{byStore: map[*Store]*summarizer{}}

// runSummaryTick runs one pass at the store's own clock (Store.clock) on store's summarizer
// (testSummarizer) and returns how many records it held back (verdictHeld): on the real clock a
// pass at the wall clock's moment, and on a clocktest.Fake one at the moment the test moved the fake
// to, the moment the store stamps its records on.
func runSummaryTick(store *Store, pub Publisher, debounce time.Duration, logger *logging.Logger) int {
	held, _, _ := testSummarizer(store, debounce).pass(pub, logger, store.clock.Now().UnixMilli())
	return held
}

// testSummarizer returns store's summarizer, creating it and attaching it to store at the first
// call. It panics when a call passes a debounce other than the one store's first call passed, so a
// test cannot silently run with another debounce.
func testSummarizer(store *Store, debounce time.Duration) *summarizer {
	testSummarizers.Lock()
	z, ok := testSummarizers.byStore[store]
	if !ok {
		store.attachSummary()
		z = newSummarizer(store, debounce)
		testSummarizers.byStore[store] = z
	}
	testSummarizers.Unlock()
	if z.debounce != debounce {
		panic(fmt.Sprintf("testSummarizer: debounce %v on a store whose summarizer has %v", debounce, z.debounce))
	}
	return z
}

// forgetTestSummarizer drops store's summarizer from testSummarizers and detaches it from store,
// when testSummarizer attached one. openStore runs it when the test that opened store ends.
func forgetTestSummarizer(store *Store) {
	testSummarizers.Lock()
	_, attached := testSummarizers.byStore[store]
	delete(testSummarizers.byStore, store)
	testSummarizers.Unlock()
	if attached {
		store.detachSummary()
	}
}
