package store

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A partition's graph build indexes a plain column with no predicate, so PostgreSQL marks the
// concurrent build safe, and another concurrent index build in the same database does not wait
// for it: the neighbour's build finishes while the graph build is still running. The control
// builds the former definition, on the expression subvector(embedding, 1, 1024), beside the same
// neighbour build, which then waits for the graph build (pg_blocking_pids names it). Each graph
// build is cancelled once it has shown what it shows, so neither runs to its end.
func TestMeaningVectorIndexBuildLetsOtherConcurrentBuildsFinish(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	// Random vectors, so each graph insert searches a graph with no structure to shortcut it.
	exec(`insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'LABL', 'issue', 'LABL-' || g, 'LABL-' || g, 'user', 'test',
		       (select array_agg((random() - 0.5)::real) from generate_series(1, 1536) where g > 0)::public.halfvec(1536)
		  from generate_series(1, 4000) g`)
	exec(`update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	exec(`create table index_neighbour (k int); insert into index_neighbour select generate_series(1, 100)`)

	// graphBuild waits until a build on LABL's partition is in its build phase, and answers its
	// backend.
	graphBuild := func() int {
		t.Helper()
		var pid int
		testwait.Eventually(t, "a graph build on LABL's partition to reach its build phase", func() bool {
			err := db.Pool.QueryRow(ctx, `select pid from pg_stat_progress_create_index
				where relid = 'public.meaning_vectors_p_labl'::regclass and phase like 'building index%'`).Scan(&pid)
			return err == nil
		})
		return pid
	}
	stillBuilding := func(pid int) bool {
		t.Helper()
		var running bool
		if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_progress_create_index where pid = $1)`, pid).Scan(&running); err != nil {
			t.Fatal(err)
		}
		return running
	}
	cancel := func(pid int) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `select pg_cancel_backend($1)`, pid); err != nil {
			t.Fatal(err)
		}
	}
	// neighbour starts a concurrent build on index_neighbour on a connection of its own, and
	// answers that connection's backend and the channel its error comes on.
	neighbour := func(index string) (int, <-chan error) {
		t.Helper()
		conn, err := db.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var pid int
		if err := conn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			conn.Release()
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			defer conn.Release()
			_, err := conn.Exec(context.Background(), `create index concurrently `+index+` on index_neighbour (k)`)
			done <- err
		}()
		return pid, done
	}

	built := make(chan error, 1)
	go func() {
		_, err := db.BuildMeaningVectorIndexes(context.Background())
		built <- err
	}()
	buildPID := graphBuild()
	began := time.Now()
	_, done := neighbour("index_neighbour_beside_graph")
	if err := testwait.Receive(t, "the neighbour build beside the graph build", done); err != nil {
		t.Fatalf("the neighbour build beside the graph build: %v", err)
	}
	t.Logf("the neighbour build beside the graph build finished in %s", time.Since(began))
	if !stillBuilding(buildPID) {
		t.Fatalf("the graph build ended before the neighbour build did, so the neighbour proves nothing: give the partition more rows")
	}
	cancel(buildPID)
	if err := testwait.Receive(t, "the cancelled graph build", built); err == nil {
		t.Fatalf("the graph build ran to its end; it was to be cancelled")
	}

	// Control: the former definition, an index on an expression, holds the neighbour up.
	controlDone := make(chan error, 1)
	go func() {
		_, err := db.Pool.Exec(context.Background(), `create index concurrently meaning_vectors_p_labl_expression on public.meaning_vectors_p_labl
			using hnsw ((public.subvector(embedding, 1, 1024)::public.halfvec(1024)) public.halfvec_cosine_ops)
			with (m = 48, ef_construction = 400)`)
		controlDone <- err
	}()
	controlPID := graphBuild()
	began = time.Now()
	neighbourPID, done := neighbour("index_neighbour_beside_expression")
	testwait.Eventually(t, "the neighbour build to wait for the expression build", func() bool {
		var waiting bool
		if err := db.Pool.QueryRow(ctx, `select $1::int = any(pg_blocking_pids($2))`, controlPID, neighbourPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	cancel(controlPID)
	if err := testwait.Receive(t, "the cancelled expression build", controlDone); err == nil {
		t.Fatalf("control: the expression build ran to its end; it was to be cancelled")
	}
	if err := testwait.Receive(t, "the neighbour build once the expression build ended", done); err != nil {
		t.Fatalf("the neighbour build once the expression build ended: %v", err)
	}
	t.Logf("control: the neighbour build waited for the expression build until it was cancelled, %s after it started", time.Since(began))
}
