//go:build testhooks

package search_test

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/metrics"
)

func prewarmScopeSet(t *testing.T, database *store.Store, scope searchkit.MeaningPrewarmScope) (graphs, others map[string]int64) {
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
		select oid::regclass::text, graph, pg_relation_size(oid) / 8192 from rels`, scope == searchkit.MeaningPrewarmRerank)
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

func meaningVectorPartitionOf(t *testing.T, database *store.Store, project string) string {
	t.Helper()
	var partition string
	if err := database.Pool.QueryRow(context.Background(), `select public.meaning_vectors_partition_name($1)`, project).Scan(&partition); err != nil {
		t.Fatal(err)
	}
	return partition
}

func graphRecorded(t *testing.T, database *store.Store, graph string) bool {
	t.Helper()
	var recorded bool
	if err := database.Pool.QueryRow(context.Background(), `select exists (select from meaning_vectors_residency where graph_oid = to_regclass($1))`,
		graph).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	return recorded
}

func TestThePrewarmStartsOnceTheFillIsDoneWithTheArmsOff(t *testing.T) {
	t.Parallel()
	w := buildVectorArmWorld(t, "VFIL", testserver.TestServerOptions{})
	graphs(t, w.database)
	apitest.SeedExec(t, w.database, "the fill not done", `update meaning_vectors_fill set done = false`)
	partition := meaningVectorPartitionOf(t, w.database, "VFIL")
	residency := searchkit.NewMeaningVectorResidency()
	start := time.Now()
	fake := clocktest.New(start)
	(*searchkit.MeaningVectorResidencyClockForTest(residency)) = fake
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		searchkit.RunMeaningVectorPrewarm(ctx, w.database, residency, searchkit.DefaultMeaningVectorPrewarm)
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
		fake.AwaitArmedAt(t, "the prewarm's wait for the fill", start.Add(time.Duration(interval)*searchkit.MeaningVectorPrewarmEveryForTest))
		if n := rows(); n != 0 {
			t.Fatalf("after %d intervals with the fill not done the prewarm wrote %d residency rows, want none", interval-1, n)
		}
		if interval == 2 {
			apitest.SeedExec(t, w.database, "the fill done", `update meaning_vectors_fill set done = true`)
		}
		fake.Advance(searchkit.MeaningVectorPrewarmEveryForTest)
	}
	fake.AwaitArmedAt(t, "the prewarm's wait after its first pass", start.Add(3*searchkit.MeaningVectorPrewarmEveryForTest))
	indexes, err := store.ReadMeaningVectorIndexes(context.Background(), w.database.Pool)
	indexes = slices.DeleteFunc(indexes, func(index store.MeaningVectorIndex) bool { return index.Project != "VFIL" })
	if err != nil || len(indexes) == 0 {
		t.Fatalf("VFIL's graphs read %v (error %v), want its partition's graphs", indexes, err)
	}
	for _, index := range indexes {
		if !index.Resident || !graphRecorded(t, w.database, index.Index) {
			t.Errorf("one interval after the fill read done, the graph %s of %s has no residency row", index.Index, partition)
		}
	}
}

func TestAGraphLargerThanOnePassBecomesWalkable(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VBIG")
	graphs(t, w.database)
	ctx := context.Background()
	graphBlocks, otherBlocks := prewarmScopeSet(t, w.database, searchkit.MeaningPrewarmGraphs)
	total := sumBlocks(graphBlocks, otherBlocks)
	residency := searchkit.NewMeaningVectorResidency()
	(*searchkit.MeaningVectorResidencyPassBudgetForTest(residency)) = max(total/6, 1)
	passes := int((total + (*searchkit.MeaningVectorResidencyPassBudgetForTest(residency)) - 1) / (*searchkit.MeaningVectorResidencyPassBudgetForTest(residency)))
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
			3*passes, (*searchkit.MeaningVectorResidencyPassBudgetForTest(residency)), total, graphRecorded(t, w.database, graph))
	}
	if walkedAt < 2 || walkedAt > passes {
		t.Errorf("VBIG's document slice turned walked after pass %d, want after the second and within %d passes of %d blocks over %d",
			walkedAt, passes, (*searchkit.MeaningVectorResidencyPassBudgetForTest(residency)), total)
	}
	if !graphRecorded(t, w.database, graph) {
		t.Errorf("the walked slice's graph %s has no residency row", graph)
	}
}

type prewarmMetricLabels struct {
	session, scope, read string
}

type prewarmMetricSample struct {
	sequential, probe, seconds, passes float64
}

func prewarmMetricSamples(t *testing.T, registry *metrics.Registry, sessions int, scope string) []prewarmMetricSample {
	t.Helper()
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("/metrics answered %d: %s", response.Code, response.Body.String())
	}
	samples := make([]prewarmMetricSample, sessions)
	seen := map[prewarmMetricLabels]bool{}
	for line := range strings.SplitSeq(response.Body.String(), "\n") {
		if !strings.HasPrefix(line, "envoy_dispatch_meaning_prewarm_") {
			continue
		}
		metric, value, ok := strings.Cut(line, " ")
		if !ok {
			t.Fatalf("/metrics holds a prewarm sample with no value: %q", line)
		}
		name, labels, ok := strings.Cut(metric, "{")
		if !ok || !strings.HasSuffix(labels, "}") {
			t.Fatalf("/metrics holds a prewarm sample with no labels: %q", line)
		}
		var key prewarmMetricLabels
		for label := range strings.SplitSeq(strings.TrimSuffix(labels, "}"), ",") {
			name, quoted, ok := strings.Cut(label, "=")
			value, err := strconv.Unquote(quoted)
			if !ok || err != nil {
				t.Fatalf("/metrics holds an invalid prewarm label %q: %v", label, err)
			}
			switch name {
			case "session":
				key.session = value
			case "scope":
				key.scope = value
			case "read":
				key.read = value
			default:
				t.Fatalf("/metrics holds an unexpected prewarm label %q", label)
			}
		}
		session, err := strconv.Atoi(key.session)
		if err != nil || session < 0 || session >= sessions || key.scope != scope {
			t.Fatalf("/metrics holds prewarm labels %+v, want sessions 0 to %d under %s", key, sessions-1, scope)
		}
		number, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(number) || math.IsInf(number, 0) || number < 0 {
			t.Fatalf("/metrics holds an invalid prewarm value %q: %v", value, err)
		}
		sample := &samples[session]
		switch name {
		case "envoy_dispatch_meaning_prewarm_bytes_total":
			switch key.read {
			case "sequential":
				sample.sequential = number
			case "probe":
				sample.probe = number
			default:
				t.Fatalf("/metrics holds an unexpected prewarm read label %+v", key)
			}
		case "envoy_dispatch_meaning_prewarm_read_seconds_total":
			if key.read != "" {
				t.Fatalf("the read-seconds counter has a read label: %q", line)
			}
			key.read = "seconds"
			sample.seconds = number
		case "envoy_dispatch_meaning_prewarm_passes_total":
			if key.read != "" {
				t.Fatalf("the passes counter has a read label: %q", line)
			}
			key.read = "passes"
			sample.passes = number
		default:
			t.Fatalf("/metrics holds an unexpected prewarm counter %q", name)
		}
		if seen[key] {
			t.Fatalf("/metrics repeats the prewarm sample %+v", key)
		}
		seen[key] = true
	}
	for session := range sessions {
		for _, read := range []string{"sequential", "probe", "seconds", "passes"} {
			key := prewarmMetricLabels{session: strconv.Itoa(session), scope: scope, read: read}
			if !seen[key] {
				t.Errorf("/metrics has no prewarm sample %+v", key)
			}
		}
	}
	return samples
}

func TestThePrewarmPassReportsEachSessionsBytesTimeAndScope(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VLIN")
	ctx := context.Background()
	if err := w.database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, w.database, "give every graph kind of VLIN more than one block of rows",
		`insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		 select 'VLIN', k.kind, o.owner || '#x' || g, o.owner, 'user', 'test',
		        (select array_agg(case when d = 1 + g % 1536 then 1 else 0.01 end order by d) from generate_series(1, 1536) d)::halfvec(1536)
		   from unnest(array['issue', 'ask_part', 'message_block', 'document_block', 'comment_block']) k(kind)
		  cross join generate_series(1, 120) g
		  cross join lateral (select gen_random_uuid()::text || k.kind as owner) o`)
	graphs(t, w.database)
	apitest.DrainSearchItems(t, ctx, w.database)
	apitest.SeedExec(t, w.database, "read the shared buffers", `create extension if not exists pg_buffercache`)
	evict := func(t *testing.T) {
		t.Helper()
		evictRelations(t, w.database, `select c.oid from pg_class c
			where c.relkind in ('r', 'i', 't') and c.relnamespace in ('public'::regnamespace, 'pg_toast'::regnamespace)`)
	}
	allRecorded := func(t *testing.T) bool {
		t.Helper()
		indexes, err := store.ReadMeaningVectorIndexes(ctx, w.database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return !slices.ContainsFunc(indexes, func(index store.MeaningVectorIndex) bool { return !index.Resident })
	}
	forget := func(t *testing.T) {
		t.Helper()
		apitest.SeedExec(t, w.database, "clear the residency", `truncate meaning_vectors_residency`)
	}
	graphBlocks, otherBlocks := prewarmScopeSet(t, w.database, searchkit.MeaningPrewarmGraphs)
	total := sumBlocks(graphBlocks, otherBlocks)
	runPass := func(t *testing.T, residency *searchkit.MeaningVectorResidency, registry *metrics.Registry, before []prewarmMetricSample) []prewarmMetricSample {
		t.Helper()
		evict(t)
		reads := searchkit.MeaningVectorResidencyPassForTest(residency, ctx, w.database, time.Minute)
		after := prewarmMetricSamples(t, registry, (*searchkit.MeaningVectorResidencyPrewarmForTest(residency)).Sessions, (*searchkit.MeaningVectorResidencyPrewarmForTest(residency)).Scope.String())
		if len(reads) != len(after) {
			t.Fatalf("the pass returned %d sessions, want %d", len(reads), len(after))
		}
		for session, read := range reads {
			if searchkit.MeaningSessionReadSessionForTest(&read) != session || searchkit.MeaningSessionReadReadsUnavailableForTest(&read) != nil {
				t.Fatalf("session %d returned %+v, want its ordinal and available backend reads", session, read)
			}
			if after[session].passes != before[session].passes+1 {
				t.Errorf("session %d's passes rose from %v to %v, want one", session, before[session].passes, after[session].passes)
			}
			if got, want := after[session].sequential-before[session].sequential, float64(searchkit.MeaningSessionReadBlocksForTest(&read)*8192); got != want {
				t.Errorf("session %d's sequential counter rose by %v, want the pass's %v bytes", session, got, want)
			}
			if got, want := after[session].probe-before[session].probe, float64(searchkit.MeaningSessionReadProbeBytesForTest(&read)); got != want {
				t.Errorf("session %d's probe counter rose by %v, want the pass's %v bytes", session, got, want)
			}
			if got, want := after[session].seconds-before[session].seconds, searchkit.MeaningSessionReadReadTimeForTest(&read).Seconds(); math.Abs(got-want) > 1e-9 {
				t.Errorf("session %d's read-seconds counter rose by %v, want its backend's %v seconds", session, got, want)
			}
		}
		return after
	}
	run := func(t *testing.T, residency *searchkit.MeaningVectorResidency, registry *metrics.Registry) []prewarmMetricSample {
		t.Helper()
		before := make([]prewarmMetricSample, (*searchkit.MeaningVectorResidencyPrewarmForTest(residency)).Sessions)
		for pass := 0; pass < 20 && !allRecorded(t); pass++ {
			before = runPass(t, residency, registry, before)
		}
		if !allRecorded(t) {
			t.Fatal("20 passes recorded not every graph")
		}
		return before
	}

	t.Run("graphs, two sessions", func(t *testing.T) {
		residency := searchkit.NewMeaningVectorResidency()
		(*searchkit.MeaningVectorResidencyPrewarmForTest(residency)) = searchkit.MeaningVectorPrewarm{Scope: searchkit.MeaningPrewarmGraphs, Sessions: 2}
		(*searchkit.MeaningVectorResidencyPassBudgetForTest(residency)) = max(total/3, 1)
		registry := metrics.New()
		searchkit.RegisterMeaningGraphMisses(registry, residency)
		after := run(t, residency, registry)
		var sequential float64
		for session, sample := range after {
			sequential += sample.sequential
			if sample.probe != 0 {
				t.Errorf("session %d under graphs counted %v probe bytes, want 0", session, sample.probe)
			}
		}
		if sequential != float64(total*8192) {
			t.Errorf("the graphs scope's sessions counted %v sequential bytes, want its %d blocks times 8,192, %d", sequential, total, total*8192)
		}
		idle := runPass(t, residency, registry, after)
		for session, sample := range idle {
			if sample.sequential != after[session].sequential || sample.probe != after[session].probe || sample.seconds != after[session].seconds {
				t.Errorf("idle session %d changed its bytes or read time from %+v to %+v", session, after[session], sample)
			}
		}
	})

	t.Run("rerank, two sessions", func(t *testing.T) {
		forget(t)
		residency := searchkit.NewMeaningVectorResidency()
		(*searchkit.MeaningVectorResidencyPrewarmForTest(residency)) = searchkit.MeaningVectorPrewarm{Scope: searchkit.MeaningPrewarmRerank, Sessions: 2}
		rerankGraphs, rerankOthers := prewarmScopeSet(t, w.database, searchkit.MeaningPrewarmRerank)
		(*searchkit.MeaningVectorResidencyPassBudgetForTest(residency)) = max(sumBlocks(rerankGraphs, rerankOthers)/3, 1)
		registry := metrics.New()
		searchkit.RegisterMeaningGraphMisses(registry, residency)
		var probed float64
		for _, sample := range run(t, residency, registry) {
			probed += sample.probe
		}
		if probed <= 0 {
			t.Errorf("the rerank scope's sessions counted %v probe bytes, want more than 0", probed)
		}
	})

	t.Run("a pass cut off inside a graph", func(t *testing.T) {
		forget(t)
		indexes, err := store.ReadMeaningVectorIndexes(ctx, w.database.Pool)
		if err != nil || len(indexes) == 0 {
			t.Fatalf("the graphs read %v (error %v)", indexes, err)
		}
		first := indexes[0]
		if first.Blocks < 2 {
			t.Fatalf("the first graph %s holds %d blocks, so no pass can be cut inside it", first.Index, first.Blocks)
		}
		cut := sumBlocks(otherBlocks) + first.Blocks/2
		residency := searchkit.NewMeaningVectorResidency()
		(*searchkit.MeaningVectorResidencyPassBudgetForTest(residency)) = cut
		registry := metrics.New()
		searchkit.RegisterMeaningGraphMisses(registry, residency)
		after := runPass(t, residency, registry, make([]prewarmMetricSample, 1))
		if after[0].sequential != float64(cut*8192) {
			t.Errorf("the pass cut inside %s counted %v sequential bytes, want %d", first.Index, after[0].sequential, cut*8192)
		}
		var recorded int
		if err := w.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_residency`).Scan(&recorded); err != nil {
			t.Fatal(err)
		}
		if recorded != 0 {
			t.Errorf("the pass cut inside %s recorded %d graphs, want none", first.Index, recorded)
		}
		for pass := 0; pass < 20 && !allRecorded(t); pass++ {
			after = runPass(t, residency, registry, after)
		}
		if !allRecorded(t) || after[0].sequential != float64(total*8192) {
			t.Errorf("the passes recorded every graph %t and counted %v sequential bytes, want all and %d", allRecorded(t), after[0].sequential, total*8192)
		}
	})
}
