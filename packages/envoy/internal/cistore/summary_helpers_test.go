package cistore

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
)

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
	held, _, _ := testSummarizer(store, debounce).pass(context.Background(), pub, logger, store.clock.Now().UnixMilli())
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

// RunSummaryPass runs one pass of store's summarizer at the store's own clock, as runSummaryTick
// does, for the rows of package cistore_test, and forgets the summarizer when t ends. It answers
// how many records the pass held back.
func RunSummaryPass(t testing.TB, store *Store, pub Publisher, debounce time.Duration, logger *logging.Logger) int {
	t.Helper()
	t.Cleanup(func() { forgetTestSummarizer(store) })
	return runSummaryTick(store, pub, debounce, logger)
}

// BuildBeforesSettlement is the settlement the build before's summary loop publishes of st (its
// SummaryOf): this build's settlement of st with no Ext, every check in the group the build
// before gives it (buildBeforesPlacement). TestTheBuildBeforesGroupsAreItsFoldOfTheSameRecord holds
// it to the settlements main published.
func BuildBeforesSettlement(st State) Summary {
	st.Ext = nil
	return summaryOf(st, buildBeforesPlacement)
}
