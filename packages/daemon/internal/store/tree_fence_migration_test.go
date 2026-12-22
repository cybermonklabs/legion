package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// treeFenceVersion is the tree fence migration, and treeFenceLockBudget the time its header gives
// its tries to take every fenced table's lock before it gives up.
const (
	treeFenceVersion    = 20261222035058
	treeFenceLockBudget = 15 * time.Second
	treeFenceTriggers   = 84
)

// daemonRecoveriesVersion installs a fence trigger on recoveries and needs the fence function.
const daemonRecoveriesVersion = 20261222053042

// migrateBeforeTreeFence applies migrations through the one before the fence and returns the
// fence migration. In particular, the listener_reports table still exists in this fixture.
func migrateBeforeTreeFence(t *testing.T, st *Store) migrations.Migration {
	t.Helper()
	ctx := t.Context()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version == treeFenceVersion {
			return migration
		}
		if _, err := st.apply(ctx, migration); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
	t.Fatalf("no embedded migration is version %d", treeFenceVersion)
	return migrations.Migration{}
}

// fenceWriterStore returns a store just before the fence migration, that migration, and another
// session's transaction holding a row lock on listener_reports, the last table the fence locks.
func fenceWriterStore(t *testing.T) (*Store, migrations.Migration, pgx.Tx) {
	t.Helper()
	ctx := t.Context()
	dsn := emptyDatabase(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	st.Pool().UseProject(testProject)
	t.Cleanup(st.Close)
	fence := migrateBeforeTreeFence(t, st)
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
		`select count(*) from pg_trigger where tgname like '%\_tree\_fence'`).Scan(&count); err != nil {
		t.Fatalf("count the fence triggers: %v", err)
	}
	return count
}

// The migration that removes idle release can reach a database before or after the fence. In
// either order the five removed tables lose their fences and every surviving fence stays.
func TestTheTreeFenceMigrationWithIdleReleaseRemovalInEitherOrder(t *testing.T) {
	t.Parallel()
	const afterRemoval = treeFenceTriggers - 5
	for _, order := range []struct {
		name         string
		steps        [2]int
		triggerCount [2]int
	}{
		{"fence first", [2]int{treeFenceVersion, idleReleaseRemovedVersion}, [2]int{treeFenceTriggers, afterRemoval}},
		{"removal first", [2]int{idleReleaseRemovedVersion, treeFenceVersion}, [2]int{0, afterRemoval}},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			st := emptyStore(t)
			migrateBeforeTreeFence(t, st)
			for i, version := range order.steps {
				applyVersion(t, st, version)
				if got, want := fenceTriggers(t, st), order.triggerCount[i]; got != want {
					t.Fatalf("after applying %d: %d fence triggers, want %d", version, got, want)
				}
			}
			execAll(t, st, wayBackOf(t, idleReleaseRemovedVersion, idleReleaseRemovedRelease))
			if got := fenceTriggers(t, st); got != treeFenceTriggers {
				t.Fatalf("after rolling back the removal: %d fence triggers, want %d", got, treeFenceTriggers)
			}
		})
	}
	t.Run("rollback without the fence", func(t *testing.T) {
		t.Parallel()
		st := emptyStore(t)
		migrateBeforeTreeFence(t, st)
		applyVersion(t, st, idleReleaseRemovedVersion)
		execAll(t, st, wayBackOf(t, idleReleaseRemovedVersion, idleReleaseRemovedRelease))
		if got := fenceTriggers(t, st); got != 0 {
			t.Fatalf("rollback without the fence installed %d fence triggers, want none", got)
		}
		applyVersion(t, st, treeFenceVersion)
		if got := fenceTriggers(t, st); got != treeFenceTriggers {
			t.Fatalf("applying the fence after rollback: %d fence triggers, want %d", got, treeFenceTriggers)
		}
	})
	t.Run("removal recorded but a table still exists", func(t *testing.T) {
		t.Parallel()
		st := emptyStore(t)
		migrateBeforeTreeFence(t, st)
		execAll(t, st, `alter table listener_reports rename to kept_listener_reports`)
		applyVersion(t, st, idleReleaseRemovedVersion)
		execAll(t, st, `alter table kept_listener_reports rename to listener_reports`)
		applyVersion(t, st, treeFenceVersion)
		if got := fenceTriggers(t, st); got != afterRemoval+1 {
			t.Fatalf("applying the fence with listener_reports still present: %d fence triggers, want %d", got, afterRemoval+1)
		}
	})
}

func TestTheTreeFenceMigrationRefusesUnexpectedMissingTables(t *testing.T) {
	t.Parallel()
	for _, missing := range []struct {
		table     string
		removed   bool
		renameSQL string
	}{
		{"listener_reports", false, `alter table listener_reports rename to missing_listener_reports`},
		{"production_checks", true, `alter table production_checks rename to missing_production_checks`},
	} {
		t.Run(missing.table, func(t *testing.T) {
			t.Parallel()
			st := emptyStore(t)
			fence := migrateBeforeTreeFence(t, st)
			if missing.removed {
				applyVersion(t, st, idleReleaseRemovedVersion)
			}
			execAll(t, st, missing.renameSQL)
			ran, err := st.apply(t.Context(), fence)
			var pgErr *pgconn.PgError
			if ran || !errors.As(err, &pgErr) || pgErr.Code != "42P01" || !strings.Contains(pgErr.Message, `"`+missing.table+`"`) {
				t.Fatalf("fence with missing %s: applied %v, %v; want undefined-table error naming it", missing.table, ran, err)
			}
			if got := fenceTriggers(t, st); got != 0 {
				t.Fatalf("fence with missing %s left %d fence triggers, want none", missing.table, got)
			}
		})
	}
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
