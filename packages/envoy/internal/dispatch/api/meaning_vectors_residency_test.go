package api

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The residency's prewarm: what a pass reads and when, and what a search answers where a small
// project needs no graph. The fixture they share with the arms' result, ranking, visibility and
// plan tests (vectorArmWorld, graphs) is in search_meaning_vectors_test.go; the prewarm's start,
// its place across passes and its pass lines are in meaning_vectors_prewarm_test.go.

// TestASmallProjectIsReadExactlyWithNoGraph holds the exact read: a project of fewer copies of a
// kind than its graph kind's ExactBound (store.MeaningGraphKinds) is read exactly, with no graph
// built and no pass run, and the search finds the comment and the document by meaning alone, names
// +vectors and is not marked. The control is the same world on a server that reads no project
// exactly (meaningVectorExactWindows -1), where the queue, which still runs and names +vectors,
// leaves the project, with no graph, out and marks the search meaning_partial.
func TestASmallProjectIsReadExactlyWithNoGraph(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		bound         int64
	}{{"exact", "VEXA", 0}, {"control: no exact read", "VEXB", -1}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newVectorArmWorldWith(t, row.project, testServerOptions{meaningVectorExactWindows: row.bound})
			if err := w.database.EnsureMeaningVectorPartitions(context.Background()); err != nil {
				t.Fatal(err)
			}
			target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {row.project}}.Encode()
			comments, documents, shape, degraded := w.meaningMarked(t, target)
			found := slices.Equal(comments, []string{w.comment}) && slices.Equal(documents, []string{w.document}) &&
				shape == searchShapeMeaningScoped+searchShapeVectors && degraded == ""
			skipped := len(comments) == 0 && len(documents) == 0 && shape == searchShapeMeaningScoped+searchShapeVectors && degraded == contracts.SearchDegradedMeaningPartial
			if row.bound == 0 && !found || row.bound != 0 && !skipped {
				t.Errorf("the search answered the comments %v and documents %v with shape %q marked %q", comments, documents, shape, degraded)
			}
		})
	}
}

// TestAPrewarmReadsTheRowsAWalkReads holds the rerank scope to reading into shared buffers the rows
// a search with the arms reads beside the partition (meaningVectorRowsSQL): with every buffer of
// the owner, source and search tables evicted, a rerank pass leaves the page of the comment, of the
// notes' artifact, of the notes' document_search row, of the comment window's embeddings row and of
// the comment's search_items row in shared buffers. The control is a pass of the graphs scope after
// the same eviction, which reads those tables' keys and none of those rows.
func TestAPrewarmReadsTheRowsAWalkReads(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VROW")
	graphs(t, w.database)
	ctx := context.Background()
	drainSearchItems(t, ctx, w.database)
	seedExec(t, w.database, "read the shared buffers", `create extension if not exists pg_buffercache`)
	tables := []string{"comments", "artifacts", "document_search", "embeddings", "issues", "graph_nodes", "search_items"}
	evict := func() {
		t.Helper()
		for _, table := range tables {
			seedExec(t, w.database, "evict "+table, `select pg_buffercache_evict_relation(i.indexrelid::regclass) from pg_index i where i.indrelid = $1::regclass
				union all select pg_buffercache_evict_relation($1::regclass)`, table)
		}
	}
	// Each row's block is read before any eviction: a read of the row itself would put its page
	// back in shared buffers.
	rows := []struct {
		table, where, key string
		block             int64
	}{
		{table: "comments", where: "id = $1::uuid", key: w.comment},
		{table: "artifacts", where: "id = $1::uuid", key: w.document},
		{table: "document_search", where: "artifact_id = $1::uuid", key: w.document},
		{table: "embeddings", where: "kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1", key: w.comment},
		{table: "search_items", where: "kind = 'comment' and id = $1", key: w.comment},
	}
	for i, row := range rows {
		if err := w.database.Pool.QueryRow(ctx, `select (ctid::text::point)[0]::bigint from `+row.table+` where `+row.where+` limit 1`,
			row.key).Scan(&rows[i].block); err != nil {
			t.Fatalf("read the block of %s's row: %v", row.table, err)
		}
	}
	resident := func() (in []string) {
		t.Helper()
		for _, row := range rows {
			var held bool
			if err := w.database.Pool.QueryRow(ctx, `select exists (select from pg_buffercache b
				 where b.reldatabase = (select oid from pg_database where datname = current_database())
				   and b.relfilenode = pg_relation_filenode($1::regclass) and b.relblocknumber = $2)`,
				row.table, row.block).Scan(&held); err != nil {
				t.Fatalf("read whether %s's row is in shared buffers: %v", row.table, err)
			}
			if held {
				in = append(in, row.table)
			}
		}
		return in
	}
	evict()
	NewMeaningVectorResidency().Prewarm(ctx, w.database, time.Minute)
	if in := resident(); len(in) != 0 {
		t.Fatalf("control: after a pass of the graphs scope the rows of %v are in shared buffers, so this reads nothing", in)
	}
	seedExec(t, w.database, "clear the residency", `truncate meaning_vectors_residency`)
	evict()
	residency := NewMeaningVectorResidency()
	residency.prewarm = MeaningVectorPrewarm{Scope: MeaningPrewarmRerank, Sessions: 1}
	residency.Prewarm(ctx, w.database, time.Minute)
	if in, want := resident(), []string{"comments", "artifacts", "document_search", "embeddings", "search_items"}; !slices.Equal(in, want) {
		t.Errorf("after a pass of the rerank scope the rows of %v are in shared buffers, want %v", in, want)
	}
}

// TestARecordedGraphIsReadAgainOnlyOnceItsFileChanges holds the prewarm to reading no recorded
// graph again: once a pass has recorded the partition's document graph, its pages are evicted from
// shared buffers, and the next passes read none of them back and read no block at all. The control
// rebuilds the graph in place (REINDEX gives it another file), after which the next pass reads it
// again and its pages are back.
func TestARecordedGraphIsReadAgainOnlyOnceItsFileChanges(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VRRD")
	graphs(t, w.database)
	ctx := context.Background()
	seedExec(t, w.database, "read the shared buffers", `create extension if not exists pg_buffercache`)
	graph := store.MeaningGraphName(meaningVectorPartitionOf(t, w.database, "VRRD"), "document")
	pages := func() (n int) {
		t.Helper()
		if err := w.database.Pool.QueryRow(ctx, `select count(*) from pg_buffercache
			where reldatabase = (select oid from pg_database where datname = current_database())
			  and relfilenode = pg_relation_filenode($1::regclass)`, graph).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	residency := NewMeaningVectorResidency()
	residency.pass(ctx, w.database, time.Minute)
	if !graphRecorded(t, w.database, graph) {
		t.Fatalf("the first pass recorded no row of %s", graph)
	}
	seedExec(t, w.database, "evict the document graph", `select pg_buffercache_evict_relation($1::regclass)`, graph)
	for pass := 1; pass <= 2; pass++ {
		var blocks int64
		for _, read := range residency.pass(ctx, w.database, time.Minute) {
			blocks += read.blocks
		}
		if n := pages(); n != 0 || blocks != 0 {
			t.Errorf("pass %d after the record read %d blocks and left %d pages of the recorded graph %s in shared buffers, want none", pass, blocks, n, graph)
		}
	}
	seedExec(t, w.database, "rebuild the document graph in place", `reindex index `+graph)
	seedExec(t, w.database, "evict the rebuilt graph", `select pg_buffercache_evict_relation($1::regclass)`, graph)
	residency.pass(ctx, w.database, time.Minute)
	if n := pages(); n == 0 {
		t.Errorf("control: the pass after the rebuild read none of %s", graph)
	}
}

// TestTheMissCheckCountsARecordedGraphsMissesAndReadsNothing holds the sampled check that replaces a
// periodic re-read: a recorded graph's misses of shared buffers since the last reading, read from
// pg_statio_all_indexes, are its sample of envoy_dispatch_meaning_graph_misses, and the pass that
// reads them reads no block. With the document graph evicted after its record, a walk of it misses,
// and the next pass's sample of that graph is above 0. The control is the pass before the walk,
// whose sample of the graph is 0.
func TestTheMissCheckCountsARecordedGraphsMissesAndReadsNothing(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VMIS")
	graphs(t, w.database)
	ctx := context.Background()
	seedExec(t, w.database, "read the shared buffers", `create extension if not exists pg_buffercache`)
	partition := meaningVectorPartitionOf(t, w.database, "VMIS")
	graph := store.MeaningGraphName(partition, "document")
	registry := metrics.New()
	residency := NewMeaningVectorResidency()
	RegisterMeaningGraphMisses(registry, residency)
	sample := func() string {
		t.Helper()
		for line := range strings.Lines(string(registry.Text("envoy_dispatch_meaning_graph_misses"))) {
			if strings.HasPrefix(line, `envoy_dispatch_meaning_graph_misses{graph="`+graph+`"}`) {
				return strings.TrimSpace(strings.TrimPrefix(line, `envoy_dispatch_meaning_graph_misses{graph="`+graph+`"}`))
			}
		}
		return ""
	}
	residency.pass(ctx, w.database, time.Minute)
	residency.pass(ctx, w.database, time.Minute)
	if got := sample(); got != "0" {
		t.Fatalf("control: before any walk the graph %s's sample is %q, want 0", graph, got)
	}
	seedExec(t, w.database, "evict the document graph", `select pg_buffercache_evict_relation($1::regclass)`, graph)
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	// The walk is forced as a search's walk is, sorts off beside the scans, so it reads the graph
	// whatever the planner's costs of a fixture this small; and its backend's counts of the graph's
	// reads go to the statistics at its commit, not up to a second later, so the pass after it reads
	// them.
	for _, statement := range []string{`set local enable_seqscan = off`, `set local enable_bitmapscan = off`, `set local enable_sort = off`,
		`select pg_stat_force_next_flush()`} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `select id from `+partition+` where kind = 'document_block'
		order by document_bits <~> (select document_bits from `+partition+` where document_bits is not null limit 1) limit 5`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var blocks int64
	for _, read := range residency.pass(ctx, w.database, time.Minute) {
		blocks += read.blocks
	}
	if got := sample(); got == "" || got == "0" || blocks != 0 {
		t.Errorf("after a walk of the evicted graph %s the pass read %d blocks and its sample is %q, want none and above 0", graph, blocks, got)
	}
}

// TestTheRowsPrewarmReadsEveryWindowInBatches holds the rows prewarm to reading the rows of every
// document and comment window of a partition across batches of its own transactions
// (meaningVectorRowsBatch): a rerank pass over a partition of more comment windows than one batch
// holds reads them all, its windows equal to the partition's. The control is a partition of fewer
// windows than one batch, read in one.
func TestTheRowsPrewarmReadsEveryWindowInBatches(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VBAT")
	ctx := context.Background()
	graphs(t, w.database)
	partition := func() int64 {
		t.Helper()
		var windows int64
		if err := w.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'VBAT' and kind in ($1, $2)`,
			refs.DocumentWindowKind, refs.ItemComment.WindowKind()).Scan(&windows); err != nil {
			t.Fatal(err)
		}
		return windows
	}
	windows := func() (read int64) {
		t.Helper()
		seedExec(t, w.database, "clear the residency", `truncate meaning_vectors_residency`)
		residency := NewMeaningVectorResidency()
		residency.prewarm = MeaningVectorPrewarm{Scope: MeaningPrewarmRerank, Sessions: 1}
		for _, session := range residency.pass(ctx, w.database, time.Minute) {
			read += session.windows
		}
		return read
	}
	if read := windows(); read != partition() || read >= meaningVectorRowsBatch {
		t.Fatalf("control: the rows prewarm read %d windows of a partition of %d, want all in one batch", read, partition())
	}
	seedExec(t, w.database, "add more comment windows than one batch holds",
		`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		 select 'comment_block', 'comment/' || $1 || '#x' || g, 'window', 'h' || g, 'h' || g,
		        (select array_agg(case when d = 1 then 0.5 when d = 2 + g % 1000 then 0.5 else 0 end order by d) from generate_series(1, 1536) d)::vector,
		        $2, now()
		   from generate_series(1, $3::int) g`, w.comment, w.embedder.Identity(), meaningVectorRowsBatch+500)
	total := partition()
	if total <= meaningVectorRowsBatch {
		t.Fatalf("the partition holds %d windows, not more than one batch of %d", total, meaningVectorRowsBatch)
	}
	if read := windows(); read != total {
		t.Errorf("the rows prewarm read %d windows of a partition of %d", read, total)
	}
}
