package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	treeFenceVersion                = 20261222035058
	treeFenceLockBudget             = 15 * time.Second
	treeFenceTriggers               = 2 * 85
	sharedReturnReportsFenceVersion = 20261222161205
	blockerMergeReadsVersion        = 20261222161319
	workerEventsFenceVersion        = 20261223023410
	checkStateSerialsFenceVersion   = 20261223131850
)

const workerEventsFenceRelease = "the write fence on the worker events' tables"

const checkStateSerialsFenceRelease = "the write fence on the check states' serials and their through"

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
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version == treeFenceVersion })
	if at < 0 {
		t.Fatalf("no embedded migration is version %d", treeFenceVersion)
	}
	if _, err := st.migrate(ctx, all[:at]); err != nil {
		t.Fatalf("migrate to the release before the fence: %v", err)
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
	return st, all[at], writer
}

func fenceTriggers(t *testing.T, st *Store) int {
	t.Helper()
	var count int
	if err := st.Pool().QueryRow(context.Background(),
		`select count(*) from pg_trigger where tgname like '%\_tree\_fence' or tgname like '%\_truncate\_fence'`).Scan(&count); err != nil {
		t.Fatalf("count the fence triggers: %v", err)
	}
	return count
}

func TestTheTreeFenceMigrationWaitsOutAWriterWithinItsBudget(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, fence, writer := fenceWriterStore(t)
	writerPID := int32(writer.Conn().PgConn().PID())
	type outcome struct {
		ran bool
		err error
	}
	applied := make(chan outcome, 1)
	go func() {
		ran, err := st.apply(ctx, fence)
		applied <- outcome{ran: ran, err: err}
	}()
	var firstWait time.Time
	testwait.WithinPolling(t, treeFenceLockBudget, testwait.Poll, "the fence migration to retry its lock on listener_reports", func() bool {
		select {
		case got := <-applied:
			t.Fatalf("the fence migration ended while the writer held listener_reports: applied %t, %v", got.ran, got.err)
		default:
		}
		var wait time.Time
		err := st.Pool().QueryRow(ctx, `
			select waitstart from pg_locks
			where locktype = 'relation' and relation = 'listener_reports'::regclass
			  and database = (select oid from pg_database where datname = current_database())
			  and not granted and waitstart is not null and $1::int = any(pg_blocking_pids(pid))`, writerPID).Scan(&wait)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			t.Fatalf("observe the fence migration waiting on its writer: %v", err)
		}
		if firstWait.IsZero() {
			firstWait = wait
		}
		return !wait.Equal(firstWait)
	})
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("the other writer's commit: %v", err)
	}
	if got := testwait.Receive(t, "the fence migration after the writer commits", applied); got.err != nil || !got.ran {
		t.Fatalf("the fence migration after its writer ended: applied %t, %v; want it applied", got.ran, got.err)
	}
	if got := fenceTriggers(t, st); got != treeFenceTriggers {
		t.Errorf("the fence migration created %d fence triggers, want %d", got, treeFenceTriggers)
	}
	execAll(t, st, wayBackOf(t, treeFenceVersion, "tree fence"))
	if got := fenceTriggers(t, st); got != 0 {
		t.Errorf("the way back left %d fence triggers, want none", got)
	}
}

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
