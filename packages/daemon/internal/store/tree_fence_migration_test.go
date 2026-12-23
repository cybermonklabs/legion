package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// treeFenceVersion is the tree fence migration, and treeFenceLockBudget the time its header gives
// its tries to take every fenced table's lock before it gives up. sharedReturnReportsFenceVersion is
// 20261222161205_shared_return_reports_fence, blockerMergeReadsVersion is
// 20261222161319_blocker_merge_reads, workerEventsFenceVersion is
// 20261223023410_worker_events_fence and checkStateSerialsFenceVersion is
// 20261223131850_check_state_serials_fence, whose triggers call the fence's function, so each
// applies after the fence and its way back runs before the fence's.
const (
	treeFenceVersion                = 20261222035058
	treeFenceLockBudget             = 15 * time.Second
	treeFenceTriggers               = 2 * 85 // one row and one statement trigger per fenced table
	sharedReturnReportsFenceVersion = 20261222161205
	blockerMergeReadsVersion        = 20261222161319
	workerEventsFenceVersion        = 20261223023410
	checkStateSerialsFenceVersion   = 20261223131850
)

// workerEventsFenceRelease names the release whose way back the header of
// 20261223023410_worker_events_fence carries, as a failure to read that block names it.
const workerEventsFenceRelease = "the write fence on the worker events' tables"

// checkStateSerialsFenceRelease names the release whose way back the header of
// 20261223131850_check_state_serials_fence carries, as a failure to read that block names it.
const checkStateSerialsFenceRelease = "the write fence on the check states' serials and their through"

// fenceWriterStore opens a database at the migration immediately before the tree fence. It
// returns the unapplied fence and another session's transaction holding a row lock on
// listener_reports, the last table the fence locks.
func fenceWriterStore(t *testing.T) (*Store, migrations.Migration, pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	dsn := emptyDatabase(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	st.Pool().UseProject(testProject)
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	var fence migrations.Migration
	for _, migration := range all {
		if migration.Version >= treeFenceVersion {
			if migration.Version == treeFenceVersion {
				fence = migration
			}
			break
		}
		if _, err := st.apply(ctx, migration); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
	if fence.Version == 0 {
		t.Fatalf("no embedded migration is version %d", treeFenceVersion)
	}
	other, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the other writer's store: %v", err)
	}
	other.Pool().UseProject(testProject)
	t.Cleanup(other.Close)
	writer, err := other.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the other writer: %v", err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	if _, err := writer.Exec(ctx, `insert into listener_reports (project, ready_at) values ('OTHER', now())`); err != nil {
		t.Fatalf("the other writer's insert: %v", err)
	}
	return st, fence, writer
}

// fenceTriggers is the number of the store's fence triggers.
func fenceTriggers(t *testing.T, st *Store) int {
	t.Helper()
	var count int
	if err := st.Pool().QueryRow(context.Background(),
		`select count(*) from pg_trigger where tgname like '%\_tree\_fence' or tgname like '%\_truncate\_fence'`).Scan(&count); err != nil {
		t.Fatalf("count the fence triggers: %v", err)
	}
	return count
}

// The tree fence migration waits out another writer that holds one of the fenced tables: each try
// gives up a table it cannot lock within lock_timeout and lets every table go, and the migration
// tries again after a pause, so the writer's commit two seconds in lets the next try create every
// triggers. The control is the migration with one try, which fails after 500 ms with the writer
// still in flight.
func TestTheTreeFenceMigrationWaitsOutAWriterWithinItsBudget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, fence, writer := fenceWriterStore(t)
	const held = 2 * time.Second
	released := make(chan error, 1)
	go func() {
		time.Sleep(held)
		released <- writer.Commit(context.Background())
	}()
	start := time.Now()
	ran, err := st.apply(ctx, fence)
	elapsed := time.Since(start)
	if err := <-released; err != nil {
		t.Fatalf("the other writer's commit: %v", err)
	}
	if err != nil || !ran {
		t.Fatalf("the fence migration, beside a writer that holds listener_reports for %s: applied %v, %v after %s; want it applied once the writer commits", held, ran, err, elapsed)
	}
	if elapsed < held {
		t.Errorf("the fence migration ended after %s, before the writer that held listener_reports committed at %s", elapsed, held)
	}
	t.Logf("the fence migration created its triggers %s after it began, beside a writer that held listener_reports for %s", elapsed, held)
	if got := fenceTriggers(t, st); got != treeFenceTriggers {
		t.Errorf("the fence migration created %d fence triggers, want %d", got, treeFenceTriggers)
	}
	execAll(t, st, wayBackOf(t, treeFenceVersion, "tree fence"))
	if got := fenceTriggers(t, st); got != 0 {
		t.Errorf("the way back left %d fence triggers, want none", got)
	}
}

// The tree fence migration gives up when its budget is spent: beside a writer that never lets
// listener_reports go, it fails with lock_timeout's SQLSTATE 55P03 after treeFenceLockBudget and at
// most one more try's 500 ms lock wait, and creates no trigger, so the boot returns its error and
// the daemon's restart tries again; once the writer ends, the next run creates every trigger. The
// control is the migration with one try, which fails after 500 ms, long before its budget.
func TestTheTreeFenceMigrationGivesUpWhenItsBudgetIsSpent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, fence, writer := fenceWriterStore(t)
	start := time.Now()
	ran, err := st.apply(ctx, fence)
	elapsed := time.Since(start)
	var pgErr *pgconn.PgError
	if ran || !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("the fence migration, beside a writer that never lets listener_reports go: applied %v, %v after %s; want lock_timeout's 55P03", ran, err, elapsed)
	}
	if elapsed < treeFenceLockBudget || elapsed > treeFenceLockBudget+2*time.Second {
		t.Errorf("the fence migration gave up after %s, want its %s budget and at most one more try's lock wait", elapsed, treeFenceLockBudget)
	}
	t.Logf("the fence migration gave up after %s: %v", elapsed, err)
	if got := fenceTriggers(t, st); got != 0 {
		t.Errorf("the failed fence migration left %d fence triggers, want none", got)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatalf("end the other writer: %v", err)
	}
	if ran, err := st.apply(ctx, fence); err != nil || !ran {
		t.Fatalf("the fence migration once the writer ended: applied %v, %v", ran, err)
	}
	if got := fenceTriggers(t, st); got != treeFenceTriggers {
		t.Errorf("the fence migration's second run created %d fence triggers, want %d", got, treeFenceTriggers)
	}
}
