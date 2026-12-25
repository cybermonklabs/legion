package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The kept windows leave the hide below the upkeep's 10% churn threshold, so only its want can
// start a rebuild.
const meaningVectorKeptWindows = 2000

func meaningVectorHideFixture(t *testing.T, database *store.Store, project string) (partition, document string) {
	t.Helper()
	ctx := context.Background()
	vector := make([]float32, embed.Dimension)
	vector[0] = 1
	document = "7d7d7d7d-7d7d-47d7-87d7-7d7d7d7d7d7d"
	const kept = "7e7e7e7e-7e7e-47e7-87e7-7e7e7e7e7e7e"
	for _, statement := range []struct {
		why, sql  string
		arguments []any
	}{
		{"seed the project", `insert into projects (key, name, default_assignee) values ($1, 'Upkept', 'alice@d.example')`, nil},
		{"seed the documents", `insert into artifacts (id, project_key, slug, name, kind, created_by)
			values ($2::uuid, $1, 'hidden', 'Hidden', 'doc', '{"kind":"user","id":"alice"}'),
			       ($3::uuid, $1, 'kept', 'Kept', 'doc', '{"kind":"user","id":"alice"}')`, []any{document, kept}},
		{"record the project label fill finished", `update embeddings_project_key_backfill set done = true where $1::text <> ''`, nil},
		{"embed the documents' windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
			select 'document_block', d.id || '#b' || g, 'text ' || g, 'h' || g, 'h' || g, $3::vector, 'model', now()
			  from (values ($2::text, $4::int), ($5::text, $6::int)) d(id, windows)
			 cross join lateral generate_series(1, d.windows) g
			 where $1::text <> ''`, []any{document, embed.Literal(vector), store.MeaningVectorRebuildCopies, kept, meaningVectorKeptWindows}},
	} {
		if _, err := database.Pool.Exec(ctx, statement.sql, append([]any{project}, statement.arguments...)...); err != nil {
			t.Fatalf("%s: %v", statement.why, err)
		}
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the meaning vector partitions: %v", err)
	}
	if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatalf("build the meaning vector graphs: %v", err)
	}
	indexes, err := store.ReadMeaningVectorIndexes(ctx, database.Pool, []string{project})
	if err != nil || len(indexes) != len(store.MeaningGraphKinds) {
		t.Fatalf("%s's graphs read %+v (error %v); want one of each kind", project, indexes, err)
	}
	var copies int
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = $1 and owner_id = $2`, project, document).Scan(&copies); err != nil ||
		copies != store.MeaningVectorRebuildCopies {
		t.Fatalf("the document holds %d copies (error %v), want %d", copies, err, store.MeaningVectorRebuildCopies)
	}
	return "public." + indexes[0].Table, document
}

func TestTheIndexUpkeepServesAHidesRebuildWantAndTheCountClears(t *testing.T) {
	t.Parallel()
	const project = "UPKP"
	database := storetest.Open(t)
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	partition, document := meaningVectorHideFixture(t, database, project)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Binary: binary, Env: map[string]string{
		"DISPATCH_INDEX_UPKEEP_TABLES":        partition,
		"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY":  "64MB",
		"DISPATCH_TEST_DATABASE_GAUGE_FILE":   writeFile(t, "gauge.json", upkeepGauge),
		"DISPATCH_TEST_INDEX_UPKEEP_INTERVAL": "1s",
	}})
	process.waitHealthy(t)
	ctx := context.Background()
	count := func(sql string, arguments ...any) int {
		t.Helper()
		var n int
		if err := database.Pool.QueryRow(ctx, sql, arguments...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// The upkeep records the table it holds on its first pass; until then a hide counts nothing.
	testwait.Until(t, "the index upkeep to hold "+partition, func() (withOutput[int], bool) {
		held := count(`select count(*) from index_upkeep_tables where table_name = $1`, partition)
		return readWith(held, process.Output), held == 1
	})
	if _, err := database.Pool.Exec(ctx, `delete from artifacts where id = $1::uuid`, document); err != nil {
		t.Fatalf("delete the document: %v", err)
	}
	if hidden := count(`select meaning_vectors_hidden_since_rebuild($1)::int`, partition); hidden != store.MeaningVectorRebuildCopies {
		t.Fatalf("after the hide %s counts %d copies hidden since a rebuild, want %d", partition, hidden, store.MeaningVectorRebuildCopies)
	}
	graph := store.MeaningGraphName(partition, "document")
	testwait.Until(t, "the index upkeep to record its rebuild of "+graph, func() (withOutput[int], bool) {
		recorded := count(`select count(*) from index_upkeep where index_name = $1
			and rebuild_horizon is not null and rebuild_filenode is not null and rebuild_started_at is null`, graph)
		return readWith(recorded, process.Output), recorded == 1
	})
	testwait.Until(t, "the count of "+partition+" to clear and its want to be served", func() (withOutput[[2]int], bool) {
		state := [2]int{
			count(`select meaning_vectors_hidden_since_rebuild($1)::int`, partition),
			count(`select count(*) from index_upkeep_wants where table_name = $1`, partition),
		}
		return readWith(state, process.Output), state == [2]int{}
	})
}
