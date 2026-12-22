package api

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The residency lifecycle of the vector arms: which graphs a search walks as the database records
// them read, what a prewarm pass reads and when, and what a search answers, marked meaning_partial,
// where a large project's graph is not ready. The fixture they share with the arms' result,
// ranking, visibility and plan tests (vectorArmWorld, graphs, prewarm) is in
// search_meaning_vectors_test.go.

// TestASearchWalksNoGraphThatIsMissingColdRebuiltOrEmptiedByACrash holds the arms to the graphs the
// database records as read into shared buffers (meaning_vectors_residency): a project whose
// partition has no valid graph, a graph built and not prewarmed, a graph rebuilt since its prewarm
// concurrently (another OID) or in place (the same OID and another file), a partition rewritten in
// place (VACUUM FULL), the record emptied as crash recovery empties every unlogged table, and an
// epoch of an earlier server start, which a clean restart leaves (the window after a database
// restart or failover), and a graph rebuilt since its prewarm (the window after a rebuild), each skip
// the project's document and comment arms: the search finds neither the comment nor the document by
// meaning alone, names its shape alone, and is marked meaning_partial. The process's own state still
// holds the partition warm through each, so each is read off the database. Each has its control,
// the prewarm pass after it, after which the search finds both, names +vectors and is not marked.
func TestASearchWalksNoGraphThatIsMissingColdRebuiltOrEmptiedByACrash(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VCLD")
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {"VCLD"}}.Encode()
	falls := func(t *testing.T, why string) {
		t.Helper()
		if comments, documents, shape, degraded := w.meaningMarked(t, target); len(comments) != 0 || len(documents) != 0 || shape != searchShapeMeaningScoped || degraded != contracts.SearchDegradedMeaningPartial {
			t.Errorf("%s: the search answered the comments %v and documents %v with shape %q marked %q, want none, %q and meaning_partial",
				why, comments, documents, shape, degraded, searchShapeMeaningScoped)
		}
	}
	walks := func(t *testing.T, why string) {
		t.Helper()
		if comments, documents, shape, degraded := w.meaningMarked(t, target); !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) ||
			shape != searchShapeMeaningScoped+searchShapeVectors || degraded != "" {
			t.Fatalf("control, %s: the search answered the comments %v and documents %v with shape %q marked %q", why, comments, documents, shape, degraded)
		}
	}
	if err := w.database.EnsureMeaningVectorPartitions(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.prewarm(t)
	falls(t, "no graph")
	graphs(t, w.database)
	falls(t, "a graph built and not prewarmed")
	w.prewarm(t, "VCLD")
	walks(t, "the graph prewarmed")
	for _, change := range []struct{ why, statement string }{
		{"the graph rebuilt concurrently since its prewarm", `reindex index concurrently meaning_vectors_p_vcld_hnsw`},
		{"the graph rebuilt in place since its prewarm", `reindex index meaning_vectors_p_vcld_hnsw`},
		{"the partition rewritten in place since its prewarm", `vacuum full meaning_vectors_p_vcld`},
		{"the record emptied as crash recovery empties it", `truncate meaning_vectors_residency, meaning_vectors_residency_epochs`},
		{"an epoch of an earlier server start", `update meaning_vectors_residency_epochs set server_started = server_started - interval '1 hour'`},
	} {
		seedExec(t, w.database, change.why, change.statement)
		if warm := w.residency.Warm(); !slices.Equal(warm, []string{"VCLD"}) {
			t.Fatalf("%s: the process holds %v warm, want VCLD, so the search would not read the database", change.why, warm)
		}
		falls(t, change.why)
		w.prewarm(t, "VCLD")
		walks(t, "the pass after "+change.why)
	}
}

// TestAServerSkipsALargeProjectUntilItsOwnFirstPassPublishesIt holds the window after a server
// starts: the database records the project's graph as read (another process's pass recorded it),
// and still this process skips the project's document and comment arms, marked meaning_partial,
// until its own first pass publishes the project (meaningVectorWalkable). The server reads no
// project exactly (meaningVectorExactWindows -1), so the small fixture counts as a large project, and
// it forces no walk, so the process's own state decides. The control is the same search after this
// process's pass, with the database's record as it was: it walks, finds both, and is not marked.
func TestAServerSkipsALargeProjectUntilItsOwnFirstPassPublishesIt(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorldWith(t, "VSTR", testServerOptions{meaningVectorExactWindows: -1})
	graphs(t, w.database)
	other := NewMeaningVectorResidency()
	other.Prewarm(context.Background(), w.database, time.Minute)
	if warm := other.Warm(); !slices.Equal(warm, []string{"VSTR"}) {
		t.Fatalf("the other process's pass holds %v warm, want VSTR, so the database records nothing", warm)
	}
	if warm := w.residency.Warm(); len(warm) != 0 {
		t.Fatalf("this process holds %v warm before its first pass", warm)
	}
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {"VSTR"}}.Encode()
	if comments, documents, shape, degraded := w.meaningMarked(t, target); len(comments) != 0 || len(documents) != 0 ||
		shape != searchShapeMeaningScoped || degraded != contracts.SearchDegradedMeaningPartial {
		t.Errorf("before this process's first pass the search answered the comments %v and documents %v with shape %q marked %q, want none, %q and meaning_partial",
			comments, documents, shape, degraded, searchShapeMeaningScoped)
	}
	w.prewarm(t, "VSTR")
	if comments, documents, shape, degraded := w.meaningMarked(t, target); !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) ||
		shape != searchShapeMeaningScoped+searchShapeVectors || degraded != "" {
		t.Errorf("control: after this process's pass the search answered the comments %v and documents %v with shape %q marked %q", comments, documents, shape, degraded)
	}
}

// TestASmallProjectIsReadExactlyWithNoGraph holds the exact read: a project of fewer copies of a
// kind than store.MeaningVectorExactWindows is read exactly, with no graph built and no pass run,
// and the search finds the comment and the document by meaning alone, names +vectors and is not
// marked. The control is the same world on a server that reads no project exactly
// (meaningVectorExactWindows -1), where the project, with no graph, is skipped and marked
// meaning_partial.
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
			skipped := len(comments) == 0 && len(documents) == 0 && shape == searchShapeMeaningScoped && degraded == contracts.SearchDegradedMeaningPartial
			if row.bound == 0 && !found || row.bound != 0 && !skipped {
				t.Errorf("the search answered the comments %v and documents %v with shape %q marked %q", comments, documents, shape, degraded)
			}
		})
	}
}

// TestAPrewarmReadsTheRowsAWalkReads holds the prewarm to reading into shared buffers the rows a
// search with the arms reads beside the partition (prewarmMeaningVectorRows): with every buffer of
// the owner, source and search tables evicted, a prewarm pass leaves the page of the comment, of
// the notes' artifact, of the notes' document_search row, of the comment window's embeddings row
// and of the comment's search_items row in shared buffers.
// The control is the partition and graph prewarm alone (store.PrewarmMeaningVectorPartition) after
// the same eviction, which leaves none of them there.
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
	read, err := store.ReadMeaningVectorIndexes(ctx, w.database.Pool, []string{"VROW"})
	if err != nil || len(read) != 1 {
		t.Fatalf("read VROW's graph: %v, %v", read, err)
	}
	evict()
	if _, err := w.database.PrewarmMeaningVectorPartition(ctx, read[0]); err != nil {
		t.Fatal(err)
	}
	if in := resident(); len(in) != 0 {
		t.Fatalf("control: after the partition's prewarm alone the rows of %v are in shared buffers, so this reads nothing", in)
	}
	evict()
	w.prewarm(t, "VROW")
	if in, want := resident(), []string{"comments", "artifacts", "document_search", "embeddings", "search_items"}; !slices.Equal(in, want) {
		t.Errorf("after a prewarm pass the rows of %v are in shared buffers, want %v", in, want)
	}
}

// TestAColdPartitionLeavesTheWarmOnesUnreadUntilTheRefresh holds a pass to reading a warm
// partition again only at the refresh cadence (meaningVectorRefreshEvery), whatever stays cold. The
// passes run as a login that owns VWRA's partition and not VCLX's: pg_prewarm reads a relation only
// for a login that may select from it, and a partition's graph and TOAST table only for their
// owner, so every pass warms VWRA and leaves VCLX cold. Once the first pass has read VWRA, its
// partition and graph are evicted from shared buffers; the next pass leaves them there unread. The
// control moves the last refresh back past the cadence, after which the next pass reads VWRA again
// and its graph's pages are back.
func TestAColdPartitionLeavesTheWarmOnesUnreadUntilTheRefresh(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VWRA")
	other := createInteractionIssue(t, w.handler, "VCLX", "Rig the ketch", "The other plan.")
	otherComment := decodeBody[model.Comment](t, asOfWrite(t, w.handler, "POST", "/api/v1/issues/"+other.Key+"/comments",
		map[string]any{"body": "The hull needs fresh tar."}, "alice")).ID
	w.embedPost(t, "comment", otherComment, angledVector(0.95, 7))
	processAllPending(t, w.database, w.embedder)
	graphs(t, w.database)
	ctx := context.Background()
	seedExec(t, w.database, "install pg_prewarm and pg_buffercache", `create extension if not exists pg_prewarm; create extension if not exists pg_buffercache`)
	role := "meaning_prewarm_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	password := strings.ReplaceAll(uuid.NewString(), "-", "")
	var owner string
	if err := w.database.Pool.QueryRow(ctx, `select current_user`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	seedExec(t, w.database, "make the prewarm's login", `create role `+role+` login password '`+password+`'`)
	testcleanup.Add(t, func() {
		for _, statement := range []string{
			`alter table meaning_vectors_p_vwra owner to ` + owner,
			`revoke all on all tables in schema public from ` + role,
			`revoke usage on schema public from ` + role,
			`drop role ` + role,
		} {
			if _, err := w.database.Pool.Exec(context.Background(), statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
	})
	seedExec(t, w.database, "let the login read every table and write the residency record",
		`grant usage on schema public to `+role+`; grant select, insert, update on all tables in schema public to `+role)
	seedExec(t, w.database, "give the login VWRA's partition", `alter table meaning_vectors_p_vwra owner to `+role)
	limited := storetest.Reopened(t, w.database, func(config *pgxpool.Config) {
		config.ConnConfig.User, config.ConnConfig.Password = role, password
		config.MinConns, config.MinIdleConns = 0, 0
	})
	residency := NewMeaningVectorResidency()
	pass := func(want ...string) {
		t.Helper()
		residency.Prewarm(ctx, limited, time.Minute)
		if got := residency.Warm(); !slices.Equal(got, want) {
			t.Fatalf("the pass holds %v warm, want %v", got, want)
		}
	}
	graphPages := func() int {
		t.Helper()
		var pages int
		if err := w.database.Pool.QueryRow(ctx, `select count(*) from pg_buffercache
			where reldatabase = (select oid from pg_database where datname = current_database())
			  and relfilenode = pg_relation_filenode('meaning_vectors_p_vwra_hnsw')`).Scan(&pages); err != nil {
			t.Fatal(err)
		}
		return pages
	}
	evict := func() {
		t.Helper()
		seedExec(t, w.database, "evict VWRA's partition and graph",
			`select pg_buffercache_evict_relation('meaning_vectors_p_vwra'), pg_buffercache_evict_relation('meaning_vectors_p_vwra_hnsw')`)
		if pages := graphPages(); pages != 0 {
			t.Fatalf("after the eviction %d pages of VWRA's graph are in shared buffers, so this reads nothing", pages)
		}
	}
	pass("VWRA")
	evict()
	pass("VWRA")
	if pages := graphPages(); pages != 0 {
		t.Errorf("a pass with VCLX still cold read VWRA's warm graph again (%d pages), before the refresh cadence", pages)
	}
	residency.refreshed = time.Now().Add(-meaningVectorRefreshEvery - time.Minute)
	pass("VWRA")
	if pages := graphPages(); pages == 0 {
		t.Errorf("control: the pass after the refresh cadence read none of VWRA's graph")
	}
}

// TestTheRowsPrewarmReadsEveryWindowInBatches holds the rows prewarm (prewarmMeaningVectorRows) to
// reading the rows of every document and comment window of a partition across batches of its own
// transactions: a partition of more comment windows than one batch holds (meaningVectorRowsBatch)
// is read whole, its window count equal to the partition's. The control is a partition of fewer
// windows than one batch, read in one.
func TestTheRowsPrewarmReadsEveryWindowInBatches(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VBAT")
	ctx := context.Background()
	if err := w.database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	partition := func() int64 {
		t.Helper()
		var windows int64
		if err := w.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'VBAT' and kind in ($1, $2)`,
			refs.DocumentWindowKind, refs.ItemComment.WindowKind()).Scan(&windows); err != nil {
			t.Fatal(err)
		}
		return windows
	}
	if read, err := prewarmMeaningVectorRows(ctx, w.database, "VBAT"); err != nil || read != partition() || read >= meaningVectorRowsBatch {
		t.Fatalf("control: the rows prewarm read %d windows (error %v) of a partition of %d, want all in one batch", read, err, partition())
	}
	seedExec(t, w.database, "add more comment windows than one batch holds",
		`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		 select 'comment_block', 'comment/' || $1 || '#x' || g, 'window', 'h' || g, 'h' || g,
		        (select array_agg(case when d = 1 then 0.5 when d = 2 + g % 1000 then 0.5 else 0 end order by d) from generate_series(1, 1536) d)::vector,
		        $2, now()
		   from generate_series(1, $3::int) g`, w.comment, w.embedder.Identity(), meaningVectorRowsBatch+500)
	windows := partition()
	if windows <= meaningVectorRowsBatch {
		t.Fatalf("the partition holds %d windows, not more than one batch of %d", windows, meaningVectorRowsBatch)
	}
	if read, err := prewarmMeaningVectorRows(ctx, w.database, "VBAT"); err != nil || read != windows {
		t.Errorf("the rows prewarm read %d windows (error %v) of a partition of %d", read, err, windows)
	}
}
