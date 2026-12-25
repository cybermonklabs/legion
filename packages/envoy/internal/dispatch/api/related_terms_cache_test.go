package api

import (
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

// TestTheQueuedLiveRowCacheAnswersARowOnlyUnderTheVersionsItWasKeptUnder holds an entry to the
// versions of the source rows it was kept under (queuedLiveRowKey): a key of the same item with
// other versions misses, the row a pick keeps under them takes the entry's place, a pick of the
// project that reads no key of an item drops its entry, and a nil cache misses every key and keeps
// nothing.
func TestTheQueuedLiveRowCacheAnswersARowOnlyUnderTheVersionsItWasKeptUnder(t *testing.T) {
	t.Parallel()
	logs := slog.New(&logtest.Recorder{})
	issue := queuedLiveRowKey{item: store.SearchItemKey{Kind: "issue", ID: "KEPT-1"}, versions: "100 none"}
	comment := queuedLiveRowKey{item: store.SearchItemKey{Kind: "comment", ID: "c-1"}, versions: "200"}
	keys := []queuedLiveRowKey{issue, comment}
	rows := []*queuedLiveRow{
		{item: issue.item, issueKey: "KEPT-1", nodeKind: "issue", nodeID: "KEPT-1", lexemes: joinLexemes([]string{"anchor"})},
		{item: comment.item, issueKey: "KEPT-1", nodeKind: "comment", nodeID: "c-1", lexemes: joinLexemes([]string{"bollard"})},
	}
	cache := newQueuedLiveRowCache(queuedLiveRowCacheBytes)
	if missed := cache.lookUp("KEPT", keys, make([]*queuedLiveRow, len(keys))); !slices.Equal(missed, []int{0, 1}) {
		t.Fatalf("an empty cache missed %v of the keys, want both", missed)
	}
	cache.keep("KEPT", keys, []int{0, 1}, rows, logs)

	got := make([]*queuedLiveRow, len(keys))
	if missed := cache.lookUp("KEPT", keys, got); len(missed) != 0 || got[0] != rows[0] || got[1] != rows[1] {
		t.Fatalf("a read of the keys the rows were kept under missed %v and answered %v, want both kept rows", missed, got)
	}

	newer := issue
	newer.versions = "101 none"
	got = make([]*queuedLiveRow, len(keys))
	if missed := cache.lookUp("KEPT", []queuedLiveRowKey{newer, comment}, got); !slices.Equal(missed, []int{0}) || got[1] != rows[1] {
		t.Fatalf("a read with a new version of the issue's rows missed %v, want the issue alone", missed)
	}
	rebuilt := &queuedLiveRow{item: issue.item, issueKey: "KEPT-1", nodeKind: "issue", nodeID: "KEPT-1", lexemes: joinLexemes([]string{"capstan"})}
	cache.keep("KEPT", []queuedLiveRowKey{newer}, []int{0}, []*queuedLiveRow{rebuilt}, logs)
	if size := cache.size(); size.entries != 1 || size.bytes != queuedLiveRowBytes(newer, rebuilt) {
		t.Fatalf("after a pick that read the issue alone the cache holds %d entries of %d bytes, want the rebuilt issue's alone, %d bytes",
			size.entries, size.bytes, queuedLiveRowBytes(newer, rebuilt))
	}
	got = make([]*queuedLiveRow, 1)
	if missed := cache.lookUp("KEPT", []queuedLiveRowKey{issue}, got); !slices.Equal(missed, []int{0}) {
		t.Fatalf("a read of the issue's earlier versions answered %v from the entry kept under its newer ones, want a miss", got[0])
	}

	var none *queuedLiveRowCache
	if missed := none.lookUp("KEPT", keys, make([]*queuedLiveRow, len(keys))); !slices.Equal(missed, []int{0, 1}) {
		t.Fatalf("a nil cache missed %v of the keys, want both", missed)
	}
	none.keep("KEPT", keys, []int{0, 1}, rows, logs)
}

// TestTheQueuedLiveRowCacheEvictsTheLeastRecentlyReadPastItsLimitAndLogsAtMostOnceAMinute holds
// the cache to its limit: past it, it evicts the entries read least recently, never holds more
// bytes than its limit, counts its evictions, and logs them in one line at most once a
// queuedLiveRowCacheLogEvery, a later line naming the evictions no line has named yet.
func TestTheQueuedLiveRowCacheEvictsTheLeastRecentlyReadPastItsLimitAndLogsAtMostOnceAMinute(t *testing.T) {
	t.Parallel()
	records := &logtest.Recorder{}
	logs := slog.New(records)
	keys := make([]queuedLiveRowKey, 5)
	rows := make([]*queuedLiveRow, len(keys))
	for at := range keys {
		keys[at] = queuedLiveRowKey{item: store.SearchItemKey{Kind: "comment", ID: fmt.Sprintf("c-%d", at)}, versions: strconv.Itoa(at)}
		rows[at] = &queuedLiveRow{item: keys[at].item, nodeKind: "comment", nodeID: keys[at].item.ID, lexemes: joinLexemes([]string{"dunnage"})}
	}
	one := queuedLiveRowBytes(keys[0], rows[0])
	cache := newQueuedLiveRowCache(2*one + one/2)
	evicted := func() []int64 {
		var lines []int64
		for _, record := range records.Records() {
			record.Attrs(func(attr slog.Attr) bool {
				if attr.Key == "evicted" {
					lines = append(lines, attr.Value.Int64())
				}
				return true
			})
		}
		return lines
	}
	held := func() []string {
		var ids []string
		for _, key := range keys {
			cache.mu.Lock()
			_, ok := cache.entries[key.item]
			cache.mu.Unlock()
			if ok {
				ids = append(ids, key.item.ID)
			}
		}
		return ids
	}

	cache.keep("KEPT", keys[:2], []int{0, 1}, rows[:2], logs)
	read := []queuedLiveRowKey{keys[1], keys[0], keys[2]}
	missed := cache.lookUp("KEPT", read, make([]*queuedLiveRow, len(read)))
	cache.keep("KEPT", read, missed, []*queuedLiveRow{rows[1], rows[0], rows[2]}, logs)
	if got := held(); !slices.Equal(got, []string{"c-0", "c-2"}) {
		t.Fatalf("past its limit the cache holds %v, want c-0 and c-2: c-1 was read least recently", got)
	}
	if size := cache.size(); size.evictions != 1 || size.bytes > cache.limit {
		t.Fatalf("the cache evicted %d entries and holds %d bytes, want 1 eviction and at most its limit of %d", size.evictions, size.bytes, cache.limit)
	}
	if lines := evicted(); !slices.Equal(lines, []int64{1}) {
		t.Fatalf("the cache logged evictions %v, want one line of 1", lines)
	}

	read = []queuedLiveRowKey{keys[0], keys[2], keys[3]}
	missed = cache.lookUp("KEPT", read, make([]*queuedLiveRow, len(read)))
	cache.keep("KEPT", read, missed, []*queuedLiveRow{rows[0], rows[2], rows[3]}, logs)
	if lines := evicted(); !slices.Equal(lines, []int64{1}) {
		t.Fatalf("an eviction within a minute of the last line logged %v, want no line more than the first", lines)
	}
	cache.mu.Lock()
	cache.loggedAt = time.Now().Add(-queuedLiveRowCacheLogEvery)
	cache.mu.Unlock()
	read = []queuedLiveRowKey{keys[2], keys[3], keys[4]}
	missed = cache.lookUp("KEPT", read, make([]*queuedLiveRow, len(read)))
	cache.keep("KEPT", read, missed, []*queuedLiveRow{rows[2], rows[3], rows[4]}, logs)
	if lines := evicted(); !slices.Equal(lines, []int64{1, 2}) {
		t.Fatalf("an eviction a minute after the last line logged %v, want a second line of the 2 evictions no line named", lines)
	}
	if size := cache.size(); size.evictions != 3 || size.bytes > cache.limit {
		t.Fatalf("the cache evicted %d entries and holds %d bytes, want 3 evictions and at most its limit of %d", size.evictions, size.bytes, cache.limit)
	}
}

// cachedPickLimitEntries is about how many entries the limit of
// TestTheCachedPickPastItsLimitEvictsAndCountsEveryRowItRead holds, far fewer than its queues name.
const cachedPickLimitEntries = 3

// TestTheCachedPickPastItsLimitEvictsAndCountsEveryRowItRead holds the cache past its limit. On the
// walk's server (wordCountWorld) with a cache of about cachedPickLimitEntries entries, it creates
// and edits items of both projects, leaving them queued, and after each round compares the picks
// as TestThePickRelatedTermsSetStatementCountsAsTheLiveRowsReadInGo does (comparePickSet): the
// cached pick on that server must count every queued row it read, the rows it evicted included, as
// the pick over the live rows read in Go does. The cache must hold no more bytes than its limit
// after each round and count its evictions. Then, once the worker has taken every queue row, a
// pick of each project must leave the cache empty: an entry leaves once no queue row names its
// item.
func TestTheCachedPickPastItsLimitEvictsAndCountsEveryRowItRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	w := newWordCountWorld(t)
	w.seed(t)
	limit := int64(cachedPickLimitEntries * (queuedLiveRowEntryOverhead + 128))
	w.served.queuedLiveRows = newQueuedLiveRowCache(limit)
	for round := range 4 {
		for _, project := range wordCountProjects {
			w.createComment(t, project)
			w.createIssue(t, project)
			w.editItem(t, project)
		}
		label := fmt.Sprintf("round %d of writes left queued", round+1)
		w.comparePickSet(t, label, w.reads("", nil))
		if size := w.served.queuedLiveRows.size(); size.bytes > limit {
			t.Errorf("%s: the cache holds %d bytes in %d entries, past its limit of %d", label, size.bytes, size.entries, limit)
		}
	}
	if size := w.served.queuedLiveRows.size(); size.evictions == 0 {
		t.Errorf("the cache counts no eviction after picks of %d entries' bytes at most over queues of both projects; it holds %d entries, %d bytes",
			cachedPickLimitEntries, size.entries, size.bytes)
	}
	drainSearchItems(t, ctx, w.database)
	for _, project := range wordCountProjects {
		if _, _, err := w.served.readRelatedTermCounts(ctx, w.database.Pool, project, []string{wordCountNoWord}, relatedExclusion{},
			model.Actor{}, everyProjectViewer); err != nil {
			t.Fatalf("pick %s with its queue taken: %v", project, err)
		}
	}
	if size := w.served.queuedLiveRows.size(); size.entries != 0 || size.bytes != 0 {
		t.Errorf("the cache holds %d entries of %d bytes once the worker took every queue row and each project was picked, want none", size.entries, size.bytes)
	}
}
