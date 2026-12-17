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

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The residency lifecycle of the vector arms: which graphs a search walks as the database records
// them read, what a prewarm pass reads and when, and how a pass meets a held horizon. The fixture
// they share with the arms' result, ranking, visibility and plan tests (vectorArmWorld, graphs,
// prewarm) is in search_meaning_vectors_test.go.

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
		residency.Prewarm(ctx, limited, nil, time.Minute)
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

// TestAPassWaitsOnAHeldHorizonOnceAndStillReachesTheColdPartitionAfterIt holds a pass to waiting
// for the database's horizon at most once (store.MeaningVectorCleanWait): four small dirty
// partitions sort before VWOC, which is cold and clean, and another login's transaction took its xid
// before the pass read them, so each of the four is held. The first takes the wait and the other
// three read the cutoff once, so the pass, bounded at 40 s, ends well inside two waits and reads
// VWOC. Waiting once for each dirty partition, 60 s, the pass would end at its bound before VWOC.
// The control: once that transaction ends, the next pass cleans all four.
func TestAPassWaitsOnAHeldHorizonOnceAndStillReachesTheColdPartitionAfterIt(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VWOC")
	dirty := []string{"VDA", "VDB", "VDC", "VDD"}
	for _, project := range dirty {
		createInteractionIssue(t, w.handler, project, "Coil the line", "A small plan.")
	}
	processAllPending(t, w.database, w.embedder)
	graphs(t, w.database)
	ctx := context.Background()
	seedExec(t, w.database, "mark the four small partitions dirty, and nothing else",
		`delete from meaning_vectors_owner_repairs; delete from meaning_vectors_dirty;
		 insert into meaning_vectors_dirty (project_key) select unnest(array['VDA', 'VDB', 'VDC', 'VDD'])`)
	read, err := store.ReadMeaningVectorIndexes(ctx, w.database.Pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, index := range read {
		if index.RepairsPending {
			t.Fatalf("%s waits on a repair, so this reads nothing of the clean", index.Project)
		}
		order = append(order, index.Project)
	}
	if want := append(slices.Clone(dirty), "VWOC"); !slices.Equal(order, want) {
		t.Fatalf("the pass reads the partitions in the order %v; want the four dirty ones before VWOC, %v", order, want)
	}
	inFlight := otherLoginSnapshot(t, w.database)
	defer func() { _ = inFlight.Rollback(ctx) }()
	var xid string
	if err := inFlight.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&xid); err != nil {
		t.Fatalf("take the other login's xid: %v", err)
	}
	started := time.Now()
	w.residency.Prewarm(ctx, w.database, w.vacuum, 40*time.Second)
	took := time.Since(started)
	if got := w.residency.Warm(); !slices.Equal(got, []string{"VWOC"}) {
		t.Errorf("with the horizon held by xid %s the pass took %s and holds %v warm; want VWOC alone, read after the four held partitions", xid, took, got)
	}
	if took >= 2*store.MeaningVectorCleanWait {
		t.Errorf("the pass took %s, two waits of %s or more: it waited for each held partition", took, store.MeaningVectorCleanWait)
	}
	if err := inFlight.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	w.residency.Prewarm(ctx, w.database, w.vacuum, time.Minute)
	if got, want := w.residency.Warm(), append(slices.Clone(dirty), "VWOC"); !slices.Equal(got, want) {
		t.Fatalf("control: once the other login's transaction ended the next pass holds %v warm, want %v", got, want)
	}
}

// TestABusyOrBrieflyHeldPartitionIsLoggedAtInfoAndALongHeldOneWarned holds a pass's lines for a
// dirty partition it leaves unclean to their levels. A partition whose VACUUM the index upkeep
// answers busy (store.MeaningVectorCleanBusy: another session holds its key), and one held
// (store.MeaningVectorCleanHeld) by another login's transaction that took its xid before the pass
// read the dirty rows, while the oldest dirty row is
// younger than meaningVectorHeldWarnAfter, are logged at INFO: both are what a pass meets while
// transactions are in flight, about once a minute for each partition and process. Held with its
// oldest dirty row 11 minutes old, the partition is warned of (meaningVectorCleanHeldLongLine). The
// control: once that transaction ends, the next pass cleans the partition and holds it warm.
func TestABusyOrBrieflyHeldPartitionIsLoggedAtInfoAndALongHeldOneWarned(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLogs, logtest.SetDefault).
	w := newVectorArmWorld(t, "VLOG")
	graphs(t, w.database)
	ctx := context.Background()
	seedExec(t, w.database, "mark VLOG dirty, waiting on no repair",
		`delete from meaning_vectors_owner_repairs; delete from meaning_vectors_dirty; insert into meaning_vectors_dirty (project_key) values ('VLOG')`)
	read, err := store.ReadMeaningVectorIndexes(ctx, w.database.Pool, []string{"VLOG"})
	if err != nil || len(read) != 1 || len(read[0].Dirty) != 1 || read[0].RepairsPending {
		t.Fatalf("VLOG's graph reads %+v (error %v); want one dirty row and no repair pending", read, err)
	}
	logs := captureLogs(t)
	// pass runs one pass and answers the level of the line it logged that names line, or "".
	pass := func(line string) string {
		t.Helper()
		from := len(logs.String())
		w.residency.Prewarm(ctx, w.database, w.vacuum, time.Minute)
		for _, logged := range strings.Split(logs.String()[from:], "\n") {
			if strings.Contains(logged, line) {
				_, level, _ := strings.Cut(logged, "level=")
				level, _, _ = strings.Cut(level, " ")
				return level
			}
		}
		return ""
	}
	other, err := w.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()
	// The index upkeep's key (indexupkeep.KeyNamespace, 0) held by another session: its
	// CleanupVacuum answers busy at once, and the pass leaves VLOG with the busy line.
	if _, err := other.Exec(ctx, `select pg_advisory_lock($1::int, 0)`, indexupkeep.KeyNamespace); err != nil {
		t.Fatal(err)
	}
	if level := pass(meaningVectorCleanBusyLine); level != "INFO" {
		t.Errorf("with the index upkeep's key held elsewhere the pass logged the busy line at %q, want INFO", level)
	}
	if _, err := other.Exec(ctx, `select pg_advisory_unlock($1::int, 0)`, indexupkeep.KeyNamespace); err != nil {
		t.Fatal(err)
	}
	inFlight := otherLoginSnapshot(t, w.database)
	defer func() { _ = inFlight.Rollback(ctx) }()
	if _, err := inFlight.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatalf("take the other login's xid: %v", err)
	}
	if level := pass(meaningVectorCleanHeldLine); level != "INFO" {
		t.Errorf("with VLOG held and its dirty row new the pass logged the held line at %q, want INFO", level)
	}
	seedExec(t, w.database, "write VLOG's dirty row 11 minutes ago", `update meaning_vectors_dirty set marked_at = marked_at - interval '11 minutes' where project_key = 'VLOG'`)
	if level := pass(meaningVectorCleanHeldLongLine); level != "WARN" {
		t.Errorf("with VLOG held and its dirty row 11 minutes old the pass logged the long-held line at %q, want WARN", level)
	}
	if err := inFlight.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	w.residency.Prewarm(ctx, w.database, w.vacuum, time.Minute)
	if warm := w.residency.Warm(); !slices.Equal(warm, []string{"VLOG"}) {
		t.Fatalf("control: once the other login's transaction ended the next pass holds %v warm, want VLOG", warm)
	}
}
