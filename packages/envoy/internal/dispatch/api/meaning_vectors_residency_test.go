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

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The residency lifecycle of the vector arms: which graphs a search walks as the database records
// them read, what a prewarm pass reads and when, and how a pass meets a partition its hides took out
// of search or left below the cap. The fixture they share with the arms' result, ranking,
// visibility and plan tests (vectorArmWorld, graphs, prewarm) is in search_meaning_vectors_test.go.

// TestASearchWalksNoGraphThatIsMissingColdRebuiltOrEmptiedByACrash holds the arms to the graphs the
// database records as read into shared buffers (meaning_vectors_residency): a project whose
// partition has no valid graph, a graph built and not prewarmed, a graph rebuilt since its prewarm
// concurrently (another OID) or in place (the same OID and another file), a partition rewritten in
// place (VACUUM FULL), the record emptied as crash recovery empties every unlogged table, and an
// epoch of an earlier server start, which a clean restart leaves, each keep the statement of before
// the arms, which finds neither the comment nor the document by meaning alone and names its shape
// alone. The process's own state still holds the partition warm through each, so each is read off
// the database. Each has its control, the prewarm pass after it, after which the search finds both
// and names +vectors.
func TestASearchWalksNoGraphThatIsMissingColdRebuiltOrEmptiedByACrash(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VCLD")
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {"VCLD"}}.Encode()
	falls := func(t *testing.T, why string) {
		t.Helper()
		if comments, documents, shape := w.meaningHits(t, target); len(comments) != 0 || len(documents) != 0 || shape != searchShapeMeaningScoped {
			t.Errorf("%s: the search answered the comments %v and documents %v with shape %q, want none and %q", why, comments, documents, shape, searchShapeMeaningScoped)
		}
	}
	walks := func(t *testing.T, why string) {
		t.Helper()
		if comments, documents, shape := w.meaningHits(t, target); !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) ||
			shape != searchShapeMeaningScoped+searchShapeVectors {
			t.Fatalf("control, %s: the search answered the comments %v and documents %v with shape %q", why, comments, documents, shape)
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

// dirtyRowsOf is how many dirty rows project has, and how many of them carry no mark.
func dirtyRowsOf(t *testing.T, database *store.Store, project string) (rows, unmarked int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `select count(*), count(*) filter (where clean_after is null)
		from meaning_vectors_dirty where project_key = $1`, project).Scan(&rows, &unmarked); err != nil {
		t.Fatal(err)
	}
	return rows, unmarked
}

// TestAPassWalksAPartitionBelowTheCapAndAsksForNoRebuild holds a pass to the cap
// (store.MeaningVectorHiddenCopiesCap). VBLW, held by the index upkeep, is warm, and a comment's few
// windows, soft-deleted and repaired, stay below the cap: the next pass keeps VBLW warm, marks the
// hide's rows and records no want, and the search still walks VBLW's graph; once a rebuild passes
// the mark, the next pass deletes the rows and VBLW stays warm. The control gives VBLW a row counting
// no copies, which takes it out of search however few copies the rows count: the pass leaves it
// cold and asks for a rebuild, and the search walks no graph, as the partition of every hide fared
// before the cap.
func TestAPassWalksAPartitionBelowTheCapAndAsksForNoRebuild(t *testing.T) {
	t.Parallel()
	const project = "VBLW"
	w := newVectorArmWorld(t, project)
	ctx := context.Background()
	hidden := w.searchAtCutWorld.comment(t, "The boom needs a new block.")
	w.embedPost(t, "comment", hidden, angledVector(0.6, 8))
	processAllPending(t, w.database, w.embedder)
	graphs(t, w.database)
	ownByUpkeep(t, w.database, project)
	w.prewarm(t, project)
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {project}}.Encode()
	seedExec(t, w.database, "soft-delete the comment", `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, hidden)
	copies := func() int {
		t.Helper()
		var n int
		if err := w.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = $1 and owner_id = $2`, project, hidden).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for deadline := time.Now().Add(time.Minute); copies() != 0; time.Sleep(100 * time.Millisecond) {
		if _, err := store.RepairMeaningVectorOwners(ctx, w.database.Pool, store.MeaningVectorOwnerRepairBatch); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the comment's repair left %d of its copies in %s", copies(), project)
		}
	}
	read, err := store.ReadMeaningVectorIndexes(ctx, w.database.Pool, []string{project})
	if err != nil || len(read) != 1 || read[0].OutOfSearch || read[0].HiddenCopies == 0 || read[0].RepairsPending {
		t.Fatalf("after the hide %s's graph reads %+v (error %v); want its hidden copies counted, below the cap, with no repair pending", project, read, err)
	}
	w.prewarm(t, project)
	if rows, unmarked := dirtyRowsOf(t, w.database, project); rows == 0 || unmarked != 0 {
		t.Errorf("after the pass %s holds %d dirty rows, %d of them unmarked; want the hide's rows, every one marked", project, rows, unmarked)
	}
	if wants := partitionWants(t, w.database, project); wants != 0 {
		t.Errorf("below the cap the pass asked for %d rebuilds of %s, want none", wants, project)
	}
	if _, _, shape := w.meaningHits(t, target); shape != searchShapeMeaningScoped+searchShapeVectors {
		t.Errorf("below the cap the search ran the shape %q; want it to walk %s's graph", shape, project)
	}
	rebuildPastMark(t, w.database, project)
	w.prewarm(t, project)
	if rows, _ := dirtyRowsOf(t, w.database, project); rows != 0 {
		t.Errorf("after a rebuild past the mark the pass left %s %d dirty rows, want none", project, rows)
	}
	seedExec(t, w.database, "give the partition an uncounted row", `insert into meaning_vectors_dirty (project_key) values ($1)`, project)
	for deadline := time.Now().Add(meaningVectorClusterWait); partitionWants(t, w.database, project) == 0; time.Sleep(50 * time.Millisecond) {
		w.residency.Prewarm(ctx, w.database, time.Minute)
		if time.Now().After(deadline) {
			t.Fatalf("control: with an uncounted row no pass asked for a rebuild of %s", project)
		}
	}
	if warm := w.residency.Warm(); slices.Contains(warm, project) {
		t.Errorf("control: with an uncounted row the pass holds %v warm, %s among them", warm, project)
	}
	if _, _, shape := w.meaningHits(t, target); strings.HasSuffix(shape, searchShapeVectors) {
		t.Errorf("control: with an uncounted row the search ran the shape %q, which walks a graph", shape)
	}
}

// TestAPassMarksAGraphlessPartitionsRowsSoItsFirstBuildCoversThem holds a pass to marking the dirty
// rows of a partition with no graph yet (store.MarkGraphlessMeaningVectorDirtyRows), so its graph's
// first build covers them (meaning_vectors_graph_builds): VGLS has its partition and no graph, and
// an uncounted row, as migration 20261216122529 or a hide before the graph writes. A pass marks
// the row; the first build, begun once no transaction older than the mark runs, records a horizon
// past it; and the next pass, with no index upkeep holding VGLS, finds it clean, reads it and holds
// it warm. The control builds VGLC's graph before any pass: the pass marks the row past the build's
// horizon, and VGLC stays cold with its row.
func TestAPassMarksAGraphlessPartitionsRowsSoItsFirstBuildCoversThem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		markedFirst   bool
	}{{"marked before the first build", "VGLS", true}, {"control: built before any pass", "VGLC", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newVectorArmWorld(t, row.project)
			ctx := context.Background()
			if err := w.database.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			seedExec(t, w.database, "forget the fixture's repairs and dirty rows", `delete from meaning_vectors_owner_repairs; delete from meaning_vectors_dirty`)
			seedExec(t, w.database, "give the partition an uncounted row, as the stale-copy migration does",
				`insert into meaning_vectors_dirty (project_key) values ($1)`, row.project)
			if !row.markedFirst {
				graphs(t, w.database)
			}
			w.residency.Prewarm(ctx, w.database, time.Minute)
			if rows, unmarked := dirtyRowsOf(t, w.database, row.project); rows != 1 || unmarked != 0 {
				t.Fatalf("after the pass %s holds %d dirty rows, %d unmarked; want its one row marked", row.project, rows, unmarked)
			}
			if row.markedFirst {
				xminPastMark(t, w.database, row.project)
				graphs(t, w.database)
			}
			w.residency.Prewarm(ctx, w.database, time.Minute)
			warm := w.residency.Warm()
			rows, _ := dirtyRowsOf(t, w.database, row.project)
			if row.markedFirst {
				if !slices.Equal(warm, []string{row.project}) || rows != 0 {
					t.Errorf("after a first build begun past the mark the pass holds %v warm and leaves %d dirty rows; want %s warm and none", warm, rows, row.project)
				}
				return
			}
			if len(warm) != 0 || rows != 1 {
				t.Errorf("control: with the graph built before the mark the pass holds %v warm and leaves %d dirty rows; want none warm and the row kept", warm, rows)
			}
		})
	}
}

// TestAHeldOrWantedPartitionIsLoggedAtInfoAndALongOneWarned holds a pass's lines for a partition out
// of search that it leaves so to their levels, and each warning to its own clock. VLOG holds an
// uncounted dirty row beside an older row that stood below the cap, as a partition dirty for days
// before the write that took it out of search does. Held by another login's transaction that took
// its xid before the row was marked, VLOG is logged at INFO while the write that took it out is
// younger than the owner repair's stall bound (meaningVectorCleanHeldLine), and that stays INFO
// with the older row 3 hours old: the control for the held clock, which the oldest dirty row would
// warn of. With the write itself 11 minutes old it is warned of (meaningVectorCleanHeldLongLine).
// Once that transaction ends, with no index upkeep holding VLOG, the pass warns that none does
// (meaningVectorNoUpkeepLine), once a process. Held by the upkeep, the pass logs the rebuild it
// waits for at INFO (meaningVectorCleanWantedLine), and that stays INFO with every dirty row 20
// hours old, past meaningVectorWantedWarnAfter: the control for the wanted clock, which the want's
// own age decides. With the want 15 hours old it is warned of (meaningVectorCleanWantedLongLine).
// The control for the whole test: after the rebuild, the next pass holds VLOG warm.
func TestAHeldOrWantedPartitionIsLoggedAtInfoAndALongOneWarned(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLogs, logtest.SetDefault).
	w := newVectorArmWorld(t, "VLOG")
	graphs(t, w.database)
	ctx := context.Background()
	seedExec(t, w.database, "take VLOG out of search with an uncounted row beside an older row below the cap, waiting on no repair",
		`delete from meaning_vectors_owner_repairs; delete from meaning_vectors_dirty;
		 insert into meaning_vectors_dirty (project_key, copies, marked_at) values ('VLOG', 1, clock_timestamp() - interval '3 hours');
		 insert into meaning_vectors_dirty (project_key) values ('VLOG')`)
	read, err := store.ReadMeaningVectorIndexes(ctx, w.database.Pool, []string{"VLOG"})
	if err != nil || len(read) != 1 || !read[0].OutOfSearch || read[0].RepairsPending {
		t.Fatalf("VLOG's graph reads %+v (error %v); want it out of search with no repair pending", read, err)
	}
	logs := captureLogs(t)
	// pass runs one pass and answers the level of the line it logged that names line, or "".
	pass := func(line string) string {
		t.Helper()
		from := len(logs.String())
		w.residency.Prewarm(ctx, w.database, time.Minute)
		for _, logged := range strings.Split(logs.String()[from:], "\n") {
			if strings.Contains(logged, line) {
				_, level, _ := strings.Cut(logged, "level=")
				level, _, _ = strings.Cut(level, " ")
				return level
			}
		}
		return ""
	}
	// until runs passes until one logs line, within meaningVectorClusterWait, and answers its level:
	// the oldest running transaction is the cluster's, so another test's can hold VLOG for a while.
	until := func(line string) string {
		t.Helper()
		for deadline := time.Now().Add(meaningVectorClusterWait); ; time.Sleep(50 * time.Millisecond) {
			if level := pass(line); level != "" {
				return level
			}
			if time.Now().After(deadline) {
				t.Fatalf("no pass within %s logged %q", meaningVectorClusterWait, line)
			}
		}
	}
	inFlight := otherLoginSnapshot(t, w.database)
	defer func() { _ = inFlight.Rollback(ctx) }()
	if level := pass(meaningVectorCleanHeldLine); level != "INFO" {
		t.Errorf("with VLOG held and its dirty row new the pass logged the held line at %q, want INFO", level)
	}
	if level := pass(meaningVectorCleanHeldLongLine); level != "" {
		t.Errorf("control: with VLOG's older row 3 hours old and the write that took it out of search new, the pass logged the long-held line at %q; want the held clock to read the write, not the oldest row", level)
	}
	seedExec(t, w.database, "write the row that took VLOG out of search 11 minutes ago",
		`update meaning_vectors_dirty set marked_at = clock_timestamp() - interval '11 minutes' where project_key = 'VLOG' and copies is null`)
	if level := pass(meaningVectorCleanHeldLongLine); level != "WARN" {
		t.Errorf("with VLOG held and the write that took it out of search 11 minutes old the pass logged the long-held line at %q, want WARN", level)
	}
	if err := inFlight.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if level := until(meaningVectorNoUpkeepLine); level != "WARN" {
		t.Errorf("with no index upkeep holding VLOG the pass logged the no-upkeep line at %q, want WARN", level)
	}
	if level := pass(meaningVectorNoUpkeepLine); level != "" {
		t.Errorf("the next pass logged the no-upkeep line again, at %q; want it once a process", level)
	}
	ownByUpkeep(t, w.database, "VLOG")
	if level := until(meaningVectorCleanWantedLine); level != "INFO" {
		t.Errorf("with VLOG waiting for its rebuild and its want new the pass logged the wanted line at %q, want INFO", level)
	}
	seedExec(t, w.database, "write every dirty row of VLOG 20 hours ago",
		`update meaning_vectors_dirty set marked_at = clock_timestamp() - interval '20 hours' where project_key = 'VLOG'`)
	if level := pass(meaningVectorCleanWantedLongLine); level != "" {
		t.Errorf("control: with VLOG's dirty rows 20 hours old and its want new, the pass logged the long-wanted line at %q; want the wanted clock to read the want, not a dirty row", level)
	}
	seedExec(t, w.database, "record VLOG's want 15 hours ago",
		`update index_upkeep_wants set wanted_at = clock_timestamp() - interval '15 hours'
		  where table_name = 'public.' || public.meaning_vectors_partition_name('VLOG')`)
	if level := until(meaningVectorCleanWantedLongLine); level != "WARN" {
		t.Errorf("with VLOG waiting 15 hours for the rebuild it asked for the pass logged the long-wanted line at %q, want WARN", level)
	}
	rebuildPastMark(t, w.database, "VLOG")
	w.prewarm(t, "VLOG")
}
