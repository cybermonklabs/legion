package api

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// If this test fails because it is brittle, delete it.
func TestMeaningVectorIndexPassBuildsAfterPartitionListFailure(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('VECT', 'Vector', 'alice')`); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done=true, paused=false, backup_ref='test backup'`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `create or replace function public.meaning_vectors_partition_name(p_key text) returns text
		language plpgsql strict as $$
		begin
		  if current_query() like '%select p.key, public.meaning_vectors_partition_name(p.key)%' then
		    raise exception 'controlled partition list failure';
		  end if;
		  return 'meaning_vectors_p_' || pg_catalog.lower(p_key);
		end $$`); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err == nil || !strings.Contains(err.Error(), "controlled partition list failure") {
		t.Fatalf("control: partition maintenance error = %v", err)
	}
	runMeaningVectorIndexPass(ctx, database)
	var valid bool
	if err := database.Pool.QueryRow(ctx, `select coalesce((select indisvalid and indisready and indislive from pg_index
		where indexrelid=to_regclass('public.meaning_vectors_p_vect_hnsw')), false)`).Scan(&valid); err != nil || !valid {
		t.Fatalf("index after maintenance failure: valid=%t error=%v", valid, err)
	}
}

func meaningVectorGraph(t *testing.T, database *store.Store, key string) (found, valid bool) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `select to_regclass($1) is not null,
		coalesce((select indisvalid and indisready and indislive from pg_index where indexrelid = to_regclass($1)), false)`,
		"public.meaning_vectors_p_"+strings.ToLower(key)+"_hnsw").Scan(&found, &valid); err != nil {
		t.Fatalf("read %s's graph: %v", key, err)
	}
	return found, valid
}

// A pass of the meaning-vector build (runMeaningVectorIndexPass) waits while another session builds
// a partial index, whose table scan its own last wait would wait for: with MVWAIT's partition
// awaiting its graph, S builds a partial index of scanned, held in its scan, and the pass beside it
// builds no graph, writes the wait at INFO and no failure at ERROR; once S has ended, the next pass
// builds MVWAIT's graph.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the pass's lines.
func TestTheMeaningVectorIndexBuildWaitsForAPartialIndexBuild(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('MVWAIT', 'Wait', 'alice')`); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done=true, paused=false, backup_ref='test backup'`); err != nil {
		t.Fatal(err)
	}
	end := startPartialIndexScan(t, database, "scanned_scan", "scanned")
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	runMeaningVectorIndexPass(ctx, database)
	if found, _ := meaningVectorGraph(t, database, "MVWAIT"); found {
		t.Fatal("MVWAIT's graph stands after the pass beside S; want no build started")
	}
	if waits := linesOf(records, slog.LevelInfo, meaningVectorIndexBuildDeferredLine); len(waits) != 1 {
		t.Fatalf("the pass beside S wrote %d wait lines at INFO; want 1", len(waits))
	}
	for _, record := range records.Records() {
		if record.Level == slog.LevelError {
			t.Fatalf("the pass beside S wrote %q at ERROR; want no failure", record.Message)
		}
	}
	end()
	runMeaningVectorIndexPass(ctx, database)
	if found, valid := meaningVectorGraph(t, database, "MVWAIT"); !found || !valid {
		t.Fatalf("MVWAIT's graph found %t, valid %t after the pass once S ended; want it valid", found, valid)
	}
}

// A pass of the meaning-vector build (runMeaningVectorIndexPass) that finds the build's key held,
// as another process's meaning-vector build holds it and a search index build does while it builds,
// builds no graph and writes the held line at INFO, which names both holders, and no failure at
// ERROR; once the key is free, the next pass builds MVHELD's graph. The control is a pass that
// passes over the held key and writes no line.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the pass's lines.
func TestTheMeaningVectorIndexBuildSaysWhoHoldsItsKey(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('MVHELD', 'Held', 'alice')`); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done=true, paused=false, backup_ref='test backup'`); err != nil {
		t.Fatal(err)
	}
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", store.MeaningVectorsIndexLockKeyForTest); err != nil {
		t.Fatalf("hold the meaning vector index build's key: %v", err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	runMeaningVectorIndexPass(ctx, database)
	if found, _ := meaningVectorGraph(t, database, "MVHELD"); found {
		t.Fatal("MVHELD's graph stands after the pass that found the key held; want no build started")
	}
	if held := linesOf(records, slog.LevelInfo, meaningVectorIndexBuildHeldLine); len(held) != 1 {
		t.Fatalf("the pass that found the key held wrote %d held lines at INFO; want 1", len(held))
	}
	for _, record := range records.Records() {
		if record.Level == slog.LevelError {
			t.Fatalf("the pass that found the key held wrote %q at ERROR; want no failure", record.Message)
		}
	}
	if _, err := holder.Exec(ctx, "select pg_advisory_unlock($1)", store.MeaningVectorsIndexLockKeyForTest); err != nil {
		t.Fatalf("free the meaning vector index build's key: %v", err)
	}
	runMeaningVectorIndexPass(ctx, database)
	if found, valid := meaningVectorGraph(t, database, "MVHELD"); !found || !valid {
		t.Fatalf("MVHELD's graph found %t, valid %t after the pass once the key was free; want it valid", found, valid)
	}
}
