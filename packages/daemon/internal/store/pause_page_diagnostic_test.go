package store

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

type pausePageDiagnostic struct {
	Index            string           `json:"index"`
	Heap             string           `json:"heap"`
	HeapTID          string           `json:"heap_tid"`
	Leaf             int64            `json:"leaf"`
	Sibling          int64            `json:"sibling"`
	Offset           int64            `json:"offset"`
	LastOffset       int64            `json:"last_offset"`
	HeapBytes        int64            `json:"heap_bytes"`
	VisibilityBytes  int64            `json:"visibility_bytes"`
	AllVisible       bool             `json:"all_visible"`
	AllFrozen        bool             `json:"all_frozen"`
	IndexBlocks      []int64          `json:"index_blocks"`
	HeapBlocks       []int64          `json:"heap_blocks"`
	VisibilityBlocks []int64          `json:"visibility_blocks"`
	Probe            pauseMeasurement `json:"probe"`
}

// visibilityGrowthCredit admits a newly present visibility-map block only when the
// actual index-only node and the cache evidence account for every block it read.
func visibilityGrowthCredit(t *testing.T, before, after, deep pausePageDiagnostic, beforeLevel, afterLevel int64) int64 {
	t.Helper()
	if before.Index != after.Index || before.Index != deep.Index || before.Heap != after.Heap || before.Heap != deep.Heap ||
		before.VisibilityBytes != 0 || after.VisibilityBytes == 0 || afterLevel < beforeLevel ||
		len(before.VisibilityBlocks) != 0 || !slices.Equal(after.VisibilityBlocks, []int64{0}) ||
		!slices.Equal(deep.VisibilityBlocks, []int64{0}) ||
		!slices.Equal(before.HeapBlocks, after.HeapBlocks) ||
		len(after.IndexBlocks)-len(before.IndexBlocks) != int(afterLevel-beforeLevel) {
		return 0
	}
	for _, block := range before.IndexBlocks {
		if !slices.Contains(after.IndexBlocks, block) {
			return 0
		}
	}
	node := func(d pausePageDiagnostic) (pgplan.Node, bool) {
		var found pgplan.Node
		count := 0
		for _, n := range pgplan.Nodes(t, pgplan.OnePlan(t, d.Probe.Plan)) {
			if n.Index == d.Index && n.Relation == d.Heap && n.Type == "Index Only Scan" && n.Loops == 1 && n.IndexSearches == 1 {
				found, count = n, count+1
			}
		}
		return found, count == 1
	}
	b, bok := node(before)
	a, aok := node(after)
	if !bok || !aok {
		return 0
	}
	blocks := func(n pgplan.Node) int64 { return int64(n.SharedHitBlocks + n.SharedReadBlocks) }
	observed := func(d pausePageDiagnostic) int64 {
		return int64(len(d.IndexBlocks) + len(d.HeapBlocks) + len(d.VisibilityBlocks))
	}
	if blocks(b) != observed(before) || blocks(a) != observed(after) ||
		blocks(a)-blocks(b) != afterLevel-beforeLevel+1 {
		return 0
	}
	return 1
}

// diagnosePausePage evicts only the isolated test database's two relations.
func diagnosePausePage(t *testing.T, st *Store, index, heap, tid string, probe pauseMeasurement) pausePageDiagnostic {
	t.Helper()
	ctx := context.Background()
	d := pausePageDiagnostic{Index: index, Heap: heap, HeapTID: tid}
	for _, extension := range []string{"pg_buffercache", "pg_visibility"} {
		if _, err := st.Pool().Exec(ctx, "create extension if not exists "+extension); err != nil {
			t.Skipf("skipping page diagnostic: %s requires superuser; CI runs it: %v", extension, err)
		}
	}
	if err := st.Pool().QueryRow(ctx, `select pg_relation_size($1::regclass), pg_relation_size($1::regclass, 'vm'), all_visible, all_frozen
		from pg_visibility_map($1::regclass, split_part(trim(leading '(' from $2::text), ',', 1)::bigint)`, heap, tid).
		Scan(&d.HeapBytes, &d.VisibilityBytes, &d.AllVisible, &d.AllFrozen); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool().QueryRow(ctx, `with leaf as materialized (
		select blkno, btpo_next from bt_multi_page_stats($1, 1, -1) where type = 'l'
	) select l.blkno, l.btpo_next, i.itemoffset, (select max(itemoffset) from bt_page_items($1, l.blkno))
	from leaf l cross join lateral bt_page_items($1, l.blkno) i
	where i.htid = $2::tid or $2::tid = any(i.tids)`, index, tid).
		Scan(&d.Leaf, &d.Sibling, &d.Offset, &d.LastOffset); err != nil {
		t.Fatalf("find %s tuple %s: %v", index, tid, err)
	}
	evict := func(relation string) {
		t.Helper()
		var evicted, skipped int
		if err := st.Pool().QueryRow(ctx, `select buffers_evicted, buffers_skipped from pg_buffercache_evict_relation($1::regclass)`, relation).Scan(&evicted, &skipped); err != nil || skipped != 0 {
			t.Fatalf("evict %s: evicted=%d skipped=%d: %v", relation, evicted, skipped, err)
		}
	}
	cached := func(relation string, fork int) []int64 {
		t.Helper()
		rows, err := st.Pool().Query(ctx, `select relblocknumber from pg_buffercache where
			relfilenode = pg_relation_filenode($1::regclass) and reldatabase = (select oid from pg_database where datname = current_database())
			and relforknumber = $2 order by relblocknumber`, relation, fork)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var blocks []int64
		for rows.Next() {
			var block int64
			if err := rows.Scan(&block); err != nil {
				t.Fatal(err)
			}
			blocks = append(blocks, block)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return blocks
	}
	contains := func(blocks []int64, block int64) bool {
		for _, b := range blocks {
			if b == block {
				return true
			}
		}
		return false
	}
	touch := func(block int64) {
		t.Helper()
		var n int
		if err := st.Pool().QueryRow(ctx, `select count(*) from bt_page_items($1, $2)`, index, block).Scan(&n); err != nil || n == 0 {
			t.Fatalf("touch %s/%d: %d rows: %v", index, block, n, err)
		}
	}
	// A touched leaf and its untouched sibling must be distinguishable.
	evict(index)
	if len(cached(index, 0)) != 0 {
		t.Fatalf("%s was not evicted", index)
	}
	touch(d.Leaf)
	if !contains(cached(index, 0), d.Leaf) || (d.Sibling != 0 && contains(cached(index, 0), d.Sibling)) {
		t.Fatal("cache control cannot distinguish the leaf and its sibling")
	}
	if d.Sibling != 0 {
		touch(d.Sibling)
		if !contains(cached(index, 0), d.Sibling) {
			t.Fatal("cache control cannot see the sibling")
		}
	}
	_ = measurePauseStatement(t, st, pauseStatement{probe.SQL, probe.Args})
	evict(index)
	evict(heap)
	if len(cached(index, 0)) != 0 || len(cached(heap, 0)) != 0 || len(cached(heap, 2)) != 0 {
		t.Fatal("probe relations remained cached after eviction")
	}
	d.Probe = measurePauseStatement(t, st, pauseStatement{probe.SQL, probe.Args})
	d.IndexBlocks, d.HeapBlocks, d.VisibilityBlocks = cached(index, 0), cached(heap, 0), cached(heap, 2)
	if !contains(d.IndexBlocks, d.Leaf) {
		t.Fatalf("probe did not read %s leaf %d", index, d.Leaf)
	}
	return d
}
