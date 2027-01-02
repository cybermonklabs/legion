package pmdoc

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"github.com/cybermonklabs/legion/dispatch/internal/bytelru"
)

func TestTheDisplayCacheHoldsNoMoreLiveHeapThanItsBound(t *testing.T) {
	useEmptyDisplayCache(t, DisplayCacheBytes)

	before := liveHeap()
	built, charged := 0, int64(0)
	for charged < 2*DisplayCacheBytes {
		markdown := fmt.Sprintf("Comment %d says %s", built, strings.Repeat("word ", 40+built%200))
		var tree json.RawMessage
		if built%2 == 0 {
			tree = DisplayJSONOf(TextSum(markdown), markdown, DisplayLatest)
		} else {
			tree = append(json.RawMessage(nil), DisplayJSONUnder(ServedSchema(), TextSum(markdown), markdown, DisplayLatest)...)
			PutStoredDisplayTreeUnder(ServedSchema(), TextSum(markdown), DisplayLatest, tree)
		}
		charged += int64(len(tree))
		built++
	}
	after := liveHeap()
	holding := after - before
	t.Logf("%d trees read, %d bytes of JSON among them; the cache charges %d bytes of its %d bound, and the live heap rose %d bytes",
		built, charged, displayCache().Held(), int64(DisplayCacheBytes), holding)
	if holding > DisplayCacheBytes {
		t.Errorf("the display-tree cache, full, holds %d bytes of live heap, over its bound of %d bytes (DisplayCacheBytes): it charges the bytes of each tree's JSON, %d, and not what holding the tree and its entry costs the heap",
			holding, int64(DisplayCacheBytes), displayCache().Held())
	}
}

func TestTheDisplayCacheTurnedOver60TimesHoldsNoMoreLiveHeapThanItsBound(t *testing.T) {
	const limit = 16 << 20
	const turnovers = 60
	const entryCharge = int64(unsafe.Sizeof(displayCacheKey{})) + displayCacheEntryBytes
	charges := make([]int64, limit/(1_000+entryCharge))
	source := make([]byte, 8_000+200)
	for length := 1_000; length <= 8_000; length += 200 {
		t.Run(fmt.Sprintf("trees of %d to %d bytes", length, length+199), func(t *testing.T) {
			useEmptyDisplayCache(t, limit)
			before := liveHeap()
			puts := 0
			put := func() int64 {
				tree := append(json.RawMessage(nil), source[:length+puts%200]...)
				PutStoredDisplayTreeUnder(ServedSchema(), TextSum(strconv.Itoa(puts)), DisplayLatest, tree)
				charge := displayCacheEntrySize(tree)
				charges[puts%len(charges)] = charge
				puts++
				return charge
			}
			for charged := int64(0); charged <= limit; {
				charged += put()
			}
			for full := puts; puts < (1+turnovers)*full; {
				put()
			}
			holding := liveHeap() - before
			held := displayCache().Held()
			entries, arrays := 0, int64(0)
			for sum := int64(0); sum < held; entries++ {
				charge := charges[(puts-1-entries)%len(charges)]
				sum += charge
				arrays += charge - entryCharge
			}
			entryHeap := float64(holding-arrays) / float64(entries)
			t.Logf("%d trees put; the cache charges %d bytes of its %d bound for %d trees, the live heap rose %d bytes, and each entry holds %.1f bytes beyond its tree's array, its key included, against the %d it is charged",
				puts, held, int64(limit), entries, holding, entryHeap, entryCharge)
			if holding > limit {
				t.Errorf("after turning over %d times the display-tree cache holds %d bytes of live heap, %d over its bound of %d: each of its %d entries holds %.1f bytes beyond its tree's array, more than the %d it is charged, so the entries cost more the longer the cache evicts",
					turnovers, holding, holding-limit, int64(limit), entries, entryHeap, entryCharge)
			}
		})
	}
}

func TestEachWayIntoTheDisplayCacheChargesATreeItsArrayItsKeyAndItsEntry(t *testing.T) {
	const markdown = "A comment *only* this test reads."
	ways := []struct {
		name string
		put  func() json.RawMessage
	}{
		{"a tree this process read", func() json.RawMessage {
			return DisplayJSONOf(TextSum(markdown), markdown, DisplayLatest)
		}},
		{"a stored tree", func() json.RawMessage {
			read := DisplayJSONUnder(ServedSchema(), TextSum(markdown), markdown, DisplayLatest)
			tree := make(json.RawMessage, len(read), len(read)+100)
			copy(tree, read)
			PutStoredDisplayTreeUnder(ServedSchema(), TextSum(markdown), DisplayLatest, tree)
			return tree
		}},
	}
	for _, way := range ways {
		t.Run(way.name, func(t *testing.T) {
			useEmptyDisplayCache(t, DisplayCacheBytes)
			tree := way.put()
			want := int64(cap(tree)) + int64(unsafe.Sizeof(displayCacheKey{})) + displayCacheEntryBytes
			if got := displayCache().Held(); got != want {
				t.Errorf("the cache charges %d bytes for a tree of %d bytes in an array of %d, want %d: the array, the key's %d bytes and the entry's %d",
					got, len(tree), cap(tree), want, unsafe.Sizeof(displayCacheKey{}), displayCacheEntryBytes)
			}
		})
	}
}

func useEmptyDisplayCache(t *testing.T, limit int64) {
	t.Helper()
	held, heldBound := displayCache, displayCacheBound
	cache := bytelru.New[displayCacheKey, json.RawMessage](limit)
	displayCache = func() *bytelru.Cache[displayCacheKey, json.RawMessage] { return cache }
	displayCacheBound = func() int64 { return limit }
	t.Cleanup(func() {
		displayCache, displayCacheBound = held, heldBound
	})
}

func liveHeap() int64 {
	runtime.GC()
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return int64(stats.HeapAlloc)
}
