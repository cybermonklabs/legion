package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// meaningVectorPartitionOutOfSearch seeds a project, an issue and one window, makes the project's
// meaning vector partition and builds its graph, then deletes the window's copy and marks the
// partition dirty with store.MeaningVectorHiddenCopiesCap hidden copies, in the transaction that
// deletes it, as a hiding write at the cap and its repair do together. It answers the partition as
// a search reads it, out of search and waiting on no repair.
func meaningVectorPartitionOutOfSearch(t *testing.T, database *store.Store, project string) store.MeaningVectorIndex {
	t.Helper()
	ctx := context.Background()
	// One window on the first axis, written as seedWindowVectors writes its vectors.
	vector := make([]float32, embed.Dimension)
	vector[0] = 1
	for _, statement := range []struct {
		why, sql  string
		arguments []any
	}{
		{"seed the project", `insert into projects (key, name, default_assignee) values ($1, 'Upkept', 'alice@d.example')`, nil},
		{"seed the issue", `insert into issues (key, project_key, number, title, created_by, rank)
			values ($1 || '-1', $1, 1, 'An issue to hide', '{"kind":"user","id":"alice"}', '00000001')`, nil},
		{"record the project label fill finished", `update embeddings_project_key_backfill set done = true where $1 <> ''`, nil},
		{"embed the issue", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
			values ('issue', $1 || '-1', 'text', 'h', 'h', $2::vector, 'model', now())
			on conflict (kind, id) do update set embedding = excluded.embedding, embedded_hash = excluded.embedded_hash,
			  model = excluded.model, embedded_at = excluded.embedded_at`, []any{embed.Literal(vector)}},
	} {
		if _, err := database.Pool.Exec(ctx, statement.sql, append([]any{project}, statement.arguments...)...); err != nil {
			t.Fatalf("%s: %v", statement.why, err)
		}
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the meaning vector partitions: %v", err)
	}
	if _, err := database.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatalf("build the meaning vector graphs: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from meaning_vectors_dirty; delete from meaning_vectors_owner_repairs`); err != nil {
		t.Fatalf("forget the dirty rows and repairs of the seed: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `with gone as (delete from meaning_vectors where project_key = $1 returning project_key)
		insert into meaning_vectors_dirty (project_key, copies) select distinct project_key, $2::integer from gone`,
		project, store.MeaningVectorHiddenCopiesCap); err != nil {
		t.Fatalf("hide the window's copy and mark its partition: %v", err)
	}
	indexes, err := store.ReadMeaningVectorIndexes(ctx, database.Pool, []string{project})
	if err != nil || len(indexes) != 1 || !indexes[0].OutOfSearch || indexes[0].RepairsPending {
		t.Fatalf("%s's graph reads %+v (error %v); want it out of search and waiting on no repair", project, indexes, err)
	}
	return indexes[0]
}

// TestTheIndexUpkeepServesAMeaningVectorWantAndTheCleanThenTakesIt runs the want end to end against
// the server's own index upkeep, where the store's tests write the record a rebuild leaves: the
// partition of a project named in DISPATCH_INDEX_UPKEEP_TABLES is out of search with its hidden
// copies at the cap, the clean asks the upkeep for a rebuild of its graph
// (store.MeaningVectorCleanWanted, one want), the running server's upkeep rebuilds that graph and
// records the horizon it began at, and the next clean answers store.MeaningVectorCleaned, deletes
// the dirty row and leaves no want for the upkeep to serve again. Its controls are in the store:
// the clean of a partition no upkeep owns answers MeaningVectorCleanNoUpkeep
// (TestACleanOfAPartitionNoUpkeepOwnsAsksForNoRebuild), and the clean that asks on every call
// leaves a want behind each rebuild (TestAPassAsksForOneRebuildWhileItsRebuildRuns).
func TestTheIndexUpkeepServesAMeaningVectorWantAndTheCleanThenTakesIt(t *testing.T) {
	t.Parallel()
	const project = "UPKP"
	database := storetest.Open(t)
	binary := cmdtest.Build(t, "envoy-dispatch")
	index := meaningVectorPartitionOutOfSearch(t, database, project)
	// The partition's own name, as migration 20261212052520 names it (meaning_vectors_partition_name).
	partition := "public." + index.Table
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Binary: binary, Env: map[string]string{
		"DISPATCH_INDEX_UPKEEP_TABLES":        partition,
		"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY":  "64MB",
		"DISPATCH_TEST_DATABASE_GAUGE_FILE":   writeFile(t, "gauge.json", upkeepGauge),
		"DISPATCH_TEST_INDEX_UPKEEP_INTERVAL": "1s",
	}})
	process.waitHealthy(t)
	ctx := context.Background()
	// The upkeep records the table it holds on its first pass; until then a want is recorded for
	// nobody (store.WantIndexUpkeep), and the clean answers MeaningVectorCleanNoUpkeep.
	clean := testwait.Until(t, "the clean of "+partition+" to ask the index upkeep for a rebuild", func() (withOutput[store.MeaningVectorClean], bool) {
		clean, err := database.CleanMeaningVectorPartition(ctx, index)
		if err != nil {
			t.Fatalf("clean %s: %v", partition, err)
		}
		return readWith(clean, process.Output), clean.Outcome == store.MeaningVectorCleanWanted
	}).read
	if wants := meaningVectorWants(t, database, partition); wants != 1 {
		t.Fatalf("the clean that asked for a rebuild left %d wants of %s, want one", wants, partition)
	}
	if clean.WantedSince.IsZero() {
		t.Errorf("the clean that asked answered no time for its want, so a pass cannot say how long it has waited")
	}
	testwait.Until(t, "the index upkeep's rebuild of "+partition+"'s graph", func() (withOutput[string], bool) {
		lines := process.logLines(`msg="`+indexupkeep.LineRebuild+`"`, "index="+partition+store.MeaningVectorGraphSuffix, "outcome=completed")
		return readWith("no completed rebuild line yet", process.Output), len(lines) > 0
	})
	cleaned := testwait.Until(t, "the clean of "+partition+" to find it clean", func() (withOutput[store.MeaningVectorClean], bool) {
		read, err := store.ReadMeaningVectorIndexes(ctx, database.Pool, []string{project})
		if err != nil || len(read) != 1 {
			t.Fatalf("read %s's graph: %+v, %v", partition, read, err)
		}
		clean, err := database.CleanMeaningVectorPartition(ctx, read[0])
		if err != nil {
			t.Fatalf("clean %s: %v", partition, err)
		}
		return readWith(clean, process.Output), clean.Outcome == store.MeaningVectorCleaned
	}).read
	if cleaned.Horizon < clean.Mark {
		t.Errorf("the clean found %s clean at the horizon %d, below the mark %d it asked the rebuild to pass", partition, cleaned.Horizon, clean.Mark)
	}
	if wants := meaningVectorWants(t, database, partition); wants != 0 {
		t.Errorf("after the rebuild and the clean %s keeps %d wants; want none: each would cost another rebuild of a graph that holds no hidden copy", partition, wants)
	}
	read, err := store.ReadMeaningVectorIndexes(ctx, database.Pool, []string{project})
	if err != nil || len(read) != 1 || len(read[0].Dirty) != 0 || read[0].OutOfSearch {
		t.Errorf("after the clean %s's graph reads %+v (error %v); want no dirty row and the graph in search", partition, read, err)
	}
}

// meaningVectorWants is how many wants of a rebuild of table index_upkeep_wants holds.
func meaningVectorWants(t *testing.T, database *store.Store, table string) int {
	t.Helper()
	var wants int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from index_upkeep_wants where table_name = $1`, table).Scan(&wants); err != nil {
		t.Fatalf("read the wants of %s: %v", table, err)
	}
	return wants
}
