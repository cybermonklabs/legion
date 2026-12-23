package cistore

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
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

var testSummarizers = struct {
	sync.Mutex
	byStore map[*Store]*summarizer
}{byStore: map[*Store]*summarizer{}}

func runSummaryTick(store *Store, pub Publisher, debounce time.Duration, logger *logging.Logger) int {
	held, _, _ := testSummarizer(store, debounce).pass(context.Background(), pub, logger, store.clock.Now().UnixMilli())
	return held
}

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

func forgetTestSummarizer(store *Store) {
	testSummarizers.Lock()
	_, attached := testSummarizers.byStore[store]
	delete(testSummarizers.byStore, store)
	testSummarizers.Unlock()
	if attached {
		store.detachSummary()
	}
}
