package api

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

// prewarmScopeSet is what a prewarm of scope reads, by relation name and its blocks, read from the
// catalog alone: for every partition of meaning_vectors that has a graph, its heap and each of its
// indexes, its btrees and its graphs, and in rerank its TOAST relation and that relation's index;
// and the owner tables' primary keys and artifacts_id_text. graphs holds the graphs, and others the
// rest.
func prewarmScopeSet(t *testing.T, database *store.Store, scope MeaningPrewarmScope) (graphs, others map[string]int64) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `with parts as (
		  select c.oid, c.reltoastrelid from pg_inherits h join pg_class c on c.oid = h.inhrelid
		   where h.inhparent = 'public.meaning_vectors'::regclass
		     and exists (select from pg_index i join pg_class x on x.oid = i.indexrelid
		                   join pg_am am on am.oid = x.relam and am.amname = 'hnsw' where i.indrelid = c.oid)
		),
		rels(oid, graph) as (
		  select p.oid, false from parts p
		  union all
		  select i.indexrelid, am.amname = 'hnsw' from parts p join pg_index i on i.indrelid = p.oid
		    join pg_class x on x.oid = i.indexrelid join pg_am am on am.oid = x.relam
		  union all
		  select p.reltoastrelid, false from parts p where $1 and p.reltoastrelid <> 0
		  union all
		  select t.indexrelid, false from parts p join pg_index t on t.indrelid = p.reltoastrelid where $1
		  union all
		  select i.indexrelid, false from pg_index i where i.indisprimary and i.indrelid = any(array['public.embeddings', 'public.artifacts',
		    'public.issues', 'public.projects', 'public.document_search', 'public.artifact_deletions', 'public.comments', 'public.messages',
		    'public.asks', 'public.graph_nodes', 'public.search_items']::regclass[])
		  union all
		  select 'public.artifacts_id_text'::regclass::oid, false
		)
		select oid::regclass::text, graph, pg_relation_size(oid) / 8192 from rels`, scope == MeaningPrewarmRerank)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	graphs, others = map[string]int64{}, map[string]int64{}
	for rows.Next() {
		var name string
		var graph bool
		var blocks int64
		if err := rows.Scan(&name, &graph, &blocks); err != nil {
			t.Fatal(err)
		}
		if graph {
			graphs[name] = blocks
		} else {
			others[name] = blocks
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return graphs, others
}

func sumBlocks(relations ...map[string]int64) (total int64) {
	for _, blocks := range relations {
		for _, n := range blocks {
			total += n
		}
	}
	return total
}

// meaningVectorPartitionOf is the name of project's partition of meaning_vectors.
func meaningVectorPartitionOf(t *testing.T, database *store.Store, project string) string {
	t.Helper()
	var partition string
	if err := database.Pool.QueryRow(context.Background(), `select public.meaning_vectors_partition_name($1)`, project).Scan(&partition); err != nil {
		t.Fatal(err)
	}
	return partition
}

// graphRecorded is whether meaning_vectors_residency holds the row of the graph named graph.
func graphRecorded(t *testing.T, database *store.Store, graph string) bool {
	t.Helper()
	var recorded bool
	if err := database.Pool.QueryRow(context.Background(), `select exists (select from meaning_vectors_residency where graph_oid = to_regclass($1))`,
		graph).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	return recorded
}

// TestThePrewarmStartsOnceTheFillIsDoneWithTheArmsOff holds RunMeaningVectorPrewarm to the fill's
// record, not the arms switch: on a server built with DISPATCH_MEANING_VECTOR_ARMS off (no residency
// handed to its searches), with the partition's graphs built, two prewarm intervals on the test
// clock while meaning_vectors_fill reads done = false write no residency row; once it reads done,
// one interval later every graph of the partition has its row. Its controls: a prewarm that does
// not read the fill's record writes rows before done, and one that starts only where the arms are
// on writes none after it.
func TestThePrewarmStartsOnceTheFillIsDoneWithTheArmsOff(t *testing.T) {
	t.Parallel()
	w := buildVectorArmWorld(t, "VFIL", testServerOptions{}, nil)
	graphs(t, w.database)
	seedExec(t, w.database, "the fill not done", `update meaning_vectors_fill set done = false`)
	partition := meaningVectorPartitionOf(t, w.database, "VFIL")
	residency := NewMeaningVectorResidency()
	start := time.Now()
	fake := clocktest.New(start)
	residency.clock = fake
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		RunMeaningVectorPrewarm(ctx, w.database, residency, DefaultMeaningVectorPrewarm)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
	})
	rows := func() (n int) {
		t.Helper()
		if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from meaning_vectors_residency`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for interval := 1; interval <= 2; interval++ {
		fake.AwaitArmedAt(t, "the prewarm's wait for the fill", start.Add(time.Duration(interval)*meaningVectorPrewarmEvery))
		if n := rows(); n != 0 {
			t.Fatalf("after %d intervals with the fill not done the prewarm wrote %d residency rows, want none", interval-1, n)
		}
		if interval == 2 {
			seedExec(t, w.database, "the fill done", `update meaning_vectors_fill set done = true`)
		}
		fake.Advance(meaningVectorPrewarmEvery)
	}
	fake.AwaitArmedAt(t, "the prewarm's wait after its first pass", start.Add(3*meaningVectorPrewarmEvery))
	indexes, err := store.ReadMeaningVectorIndexes(context.Background(), w.database.Pool, []string{"VFIL"})
	if err != nil || len(indexes) == 0 {
		t.Fatalf("VFIL's graphs read %v (error %v), want its partition's graphs", indexes, err)
	}
	for _, index := range indexes {
		if !index.Resident || !graphRecorded(t, w.database, index.Index) {
			t.Errorf("one interval after the fill read done, the graph %s of %s has no residency row", index.Index, partition)
		}
	}
}

// TestAGraphLargerThanOnePassBecomesWalkable holds the prewarm to its place across passes: with one
// session and a pass budget of a sixth of the scope's blocks, smaller than the set a document graph
// is recorded after, and the documents' exact-read bound lowered to 0 so that the partition's slice
// is a large one, the reach answers the slice cold after each pass until the one that reads the
// last range of that set, and walked after it, within the passes the scope's blocks take at that
// budget, and the graph's residency row exists. Its control is a prewarm that starts each pass over
// from each relation's first block: no row, and the slice still cold after three times as many
// passes.
func TestAGraphLargerThanOnePassBecomesWalkable(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VBIG")
	graphs(t, w.database)
	ctx := context.Background()
	graphBlocks, otherBlocks := prewarmScopeSet(t, w.database, MeaningPrewarmGraphs)
	total := sumBlocks(graphBlocks, otherBlocks)
	residency := NewMeaningVectorResidency()
	residency.passBudget = max(total/6, 1)
	passes := int((total + residency.passBudget - 1) / residency.passBudget)
	kinds := slices.Clone(store.MeaningGraphKinds)
	for i := range kinds {
		if kinds[i].Key == "document" {
			kinds[i].ExactBound = 0
		}
	}
	document := func() store.MeaningReach {
		t.Helper()
		reach, err := store.ReadMeaningReach(ctx, w.database.Pool, []string{"VBIG"}, kinds)
		if err != nil {
			t.Fatal(err)
		}
		return reach["document"]["VBIG"]
	}
	if slice := document(); slice.State != store.MeaningReachCold {
		t.Fatalf("before any pass VBIG's document slice is %+v, want cold", slice)
	}
	graph := store.MeaningGraphName(meaningVectorPartitionOf(t, w.database, "VBIG"), "document")
	walkedAt := 0
	for pass := 1; pass <= 3*passes && walkedAt == 0; pass++ {
		residency.Prewarm(ctx, w.database, time.Minute)
		switch slice := document(); slice.State {
		case store.MeaningReachWalked:
			walkedAt = pass
		case store.MeaningReachCold:
		default:
			t.Fatalf("after pass %d VBIG's document slice is %+v, want cold or walked", pass, slice)
		}
	}
	if walkedAt == 0 {
		t.Fatalf("after %d passes of %d blocks over %d, VBIG's document slice is still cold and its graph recorded %t",
			3*passes, residency.passBudget, total, graphRecorded(t, w.database, graph))
	}
	if walkedAt < 2 || walkedAt > passes {
		t.Errorf("VBIG's document slice turned walked after pass %d, want after the second and within %d passes of %d blocks over %d",
			walkedAt, passes, residency.passBudget, total)
	}
	if !graphRecorded(t, w.database, graph) {
		t.Errorf("the walked slice's graph %s has no residency row", graph)
	}
}

// prewarmPassLine is one session's line of one pass, as the prewarm logs it.
type prewarmPassLine struct {
	pass, session                                  int
	scope                                          string
	sequential, probe, recorded, left              int64
	sequentialSeconds, probeSeconds, readBytes, ms float64
}

// prewarmPassLines is each pass line logs holds after its first skip lines.
func prewarmPassLines(t *testing.T, logs *logtest.Buffer, skip int) (lines []prewarmPassLine, all int) {
	t.Helper()
	written := logtest.JSONLines(t, logs.String())
	for _, line := range written[skip:] {
		if line["msg"] != meaningVectorPrewarmPassLine {
			continue
		}
		number := func(key string) float64 {
			value, ok := line[key].(float64)
			if !ok {
				t.Fatalf("the pass line %v has no number %s", line, key)
			}
			return value
		}
		scope, _ := line["scope"].(string)
		lines = append(lines, prewarmPassLine{pass: int(number("pass")), session: int(number("session")), scope: scope,
			sequential: int64(number("sequential_bytes")), probe: int64(number("probe_bytes")),
			recorded: int64(number("graphs_recorded")), left: int64(number("graphs_left")),
			sequentialSeconds: number("sequential_seconds"), probeSeconds: number("probe_seconds"),
			readBytes: number("read_bytes"), ms: number("read_ms")})
	}
	return lines, len(written)
}

// TestThePrewarmPassLineReportsEachSessionsBytesTimeAndScope holds each session's pass line to
// every byte the session read, over passes cut by a small block budget, with every relation of the
// database evicted from shared buffers before each pass, so a probe reads storage:
//   - graphs, two sessions: over the passes that record every graph, the sessions'
//     sequential_bytes add up to the scope's blocks times 8,192, every line names scope=graphs and
//     probe_bytes=0, and each pass logs one line per session; a pass after every graph is recorded
//     still logs one line per session, each with no bytes and graphs_left=0;
//   - rerank, two sessions: every line names scope=rerank, and the probe_bytes add up to more than 0;
//   - one session with a budget of every block that is not a graph's and half the first graph's:
//     the first pass records no graph and reports exactly those blocks, and the passes after it go
//     on from there, reading each block once.
//
// Its controls: a line that counts only the blocks of the graphs it records reports too little for
// the pass cut inside a graph, and a line logged only where a pass read something fails the pass
// that reads nothing.
//
//nolint:paralleltest // logtest.SetDefault
func TestThePrewarmPassLineReportsEachSessionsBytesTimeAndScope(t *testing.T) {
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logs, nil))
	w := newVectorArmWorld(t, "VLIN")
	ctx := context.Background()
	if err := w.database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	seedExec(t, w.database, "give every graph kind of VLIN more than one block of rows",
		`insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		 select 'VLIN', k.kind, o.owner || '#x' || g, o.owner, 'user', 'test',
		        (select array_agg(case when d = 1 + g % 1536 then 1 else 0.01 end order by d) from generate_series(1, 1536) d)::halfvec(1536)
		   from unnest(array['issue', 'ask_part', 'message_block', 'document_block', 'comment_block']) k(kind)
		  cross join generate_series(1, 120) g
		  cross join lateral (select gen_random_uuid()::text || k.kind as owner) o`)
	graphs(t, w.database)
	drainSearchItems(t, ctx, w.database)
	seedExec(t, w.database, "read the shared buffers", `create extension if not exists pg_buffercache`)
	evict := func(t *testing.T) {
		t.Helper()
		seedExec(t, w.database, "evict every relation", `select count(pg_buffercache_evict_relation(c.oid)) from pg_class c
			where c.relkind in ('r', 'i', 't') and c.relnamespace in ('public'::regnamespace, 'pg_toast'::regnamespace)`)
	}
	allRecorded := func(t *testing.T) bool {
		t.Helper()
		indexes, err := store.ReadMeaningVectorIndexes(ctx, w.database.Pool, nil)
		if err != nil {
			t.Fatal(err)
		}
		return !slices.ContainsFunc(indexes, func(index store.MeaningVectorIndex) bool { return !index.Resident })
	}
	forget := func(t *testing.T) {
		t.Helper()
		seedExec(t, w.database, "clear the residency", `truncate meaning_vectors_residency`)
	}
	// run passes residency until every graph is recorded, at most limit, and answers the lines they
	// logged.
	run := func(t *testing.T, residency *MeaningVectorResidency, limit int) []prewarmPassLine {
		t.Helper()
		_, skip := prewarmPassLines(t, logs, 0)
		for pass := 0; pass < limit && !allRecorded(t); pass++ {
			evict(t)
			residency.Prewarm(ctx, w.database, time.Minute)
		}
		if !allRecorded(t) {
			t.Fatalf("%d passes recorded not every graph", limit)
		}
		lines, _ := prewarmPassLines(t, logs, skip)
		return lines
	}
	graphBlocks, otherBlocks := prewarmScopeSet(t, w.database, MeaningPrewarmGraphs)
	total := sumBlocks(graphBlocks, otherBlocks)

	t.Run("graphs, two sessions", func(t *testing.T) {
		residency := NewMeaningVectorResidency()
		residency.prewarm = MeaningVectorPrewarm{Scope: MeaningPrewarmGraphs, Sessions: 2}
		residency.passBudget = max(total/3, 1)
		lines := run(t, residency, 20)
		var sequential int64
		perPass := map[int][]int{}
		for _, line := range lines {
			sequential += line.sequential
			perPass[line.pass] = append(perPass[line.pass], line.session)
			if line.scope != "graphs" || line.probe != 0 {
				t.Errorf("the line %+v names scope %q and probe_bytes %d, want graphs and 0", line, line.scope, line.probe)
			}
		}
		if sequential != total*8192 {
			t.Errorf("the graphs scope's sessions read %d sequential bytes in all, want its %d blocks times 8,192, %d", sequential, total, total*8192)
		}
		for pass, sessions := range perPass {
			if slices.Sort(sessions); !slices.Equal(sessions, []int{1, 2}) {
				t.Errorf("pass %d logged the sessions %v, want 1 and 2", pass, sessions)
			}
		}
		_, skip := prewarmPassLines(t, logs, 0)
		residency.Prewarm(ctx, w.database, time.Minute)
		idle, _ := prewarmPassLines(t, logs, skip)
		if len(idle) != 2 {
			t.Fatalf("the pass after every graph is recorded logged %v, want one line for each of its 2 sessions", idle)
		}
		for _, line := range idle {
			if line.sequential != 0 || line.probe != 0 || line.left != 0 {
				t.Errorf("the pass after every graph is recorded logged %+v, want no bytes and graphs_left 0", line)
			}
		}
	})

	t.Run("rerank, two sessions", func(t *testing.T) {
		forget(t)
		residency := NewMeaningVectorResidency()
		residency.prewarm = MeaningVectorPrewarm{Scope: MeaningPrewarmRerank, Sessions: 2}
		rerankGraphs, rerankOthers := prewarmScopeSet(t, w.database, MeaningPrewarmRerank)
		residency.passBudget = max(sumBlocks(rerankGraphs, rerankOthers)/3, 1)
		var probed int64
		for _, line := range run(t, residency, 20) {
			probed += line.probe
			if line.scope != "rerank" {
				t.Errorf("the line %+v names scope %q, want rerank", line, line.scope)
			}
		}
		if probed <= 0 {
			t.Errorf("the rerank scope's sessions report %d probe bytes in all, want more than 0", probed)
		}
	})

	t.Run("a pass cut off inside a graph", func(t *testing.T) {
		forget(t)
		indexes, err := store.ReadMeaningVectorIndexes(ctx, w.database.Pool, nil)
		if err != nil || len(indexes) == 0 {
			t.Fatalf("the graphs read %v (error %v)", indexes, err)
		}
		first := indexes[0]
		if first.Blocks < 2 {
			t.Fatalf("the first graph %s holds %d blocks, so no pass can be cut inside it", first.Index, first.Blocks)
		}
		cut := sumBlocks(otherBlocks) + first.Blocks/2
		residency := NewMeaningVectorResidency()
		residency.passBudget = cut
		lines := run(t, residency, 20)
		if lines[0].pass != 1 || lines[0].recorded != 0 || lines[0].sequential != cut*8192 {
			t.Errorf("the pass cut inside %s logged %+v, want pass 1 with no graph recorded and %d sequential bytes, every block that is no graph's and half of it",
				first.Index, lines[0], cut*8192)
		}
		var sequential int64
		for _, line := range lines {
			sequential += line.sequential
		}
		if sequential != total*8192 {
			t.Errorf("the passes read %d sequential bytes in all, want the scope's %d blocks once, %d", sequential, total, total*8192)
		}
	})
}
