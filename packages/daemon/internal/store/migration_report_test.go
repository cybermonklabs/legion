package store

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/migrationtime"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// observedRuns sets an observer that keeps each run reported for database, puts back the one it
// replaced when t ends, and answers a read of the runs kept so far. A test that sets the process's
// one observer runs alone: a parallel test would replace it.
func observedRuns(t *testing.T, database string) func() []migrationtime.Run {
	t.Helper()
	var mu sync.Mutex
	var runs []migrationtime.Run
	previous := migrationtime.Observe(func(run migrationtime.Run) {
		if run.Database != database {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		runs = append(runs, run)
	})
	t.Cleanup(func() { migrationtime.Observe(previous) })
	return func() []migrationtime.Run {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(runs)
	}
}

// unobserved clears the process's observer until t ends, when the one it replaced goes back.
func unobserved(t *testing.T) {
	t.Helper()
	previous := migrationtime.Observe(nil)
	t.Cleanup(func() { migrationtime.Observe(previous) })
}

// schemaVersionRows is each version schema_version records, in the order they were applied.
func schemaVersionRows(t *testing.T, store *Store) []int {
	t.Helper()
	rows, err := store.pool.Query(context.Background(), "select version::int from schema_version order by applied_at, version")
	if err != nil {
		t.Fatalf("read schema_version: %v", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read schema_version: %v", err)
	}
	return versions
}

// embeddedMigrations is the set the store embeds (migrations.All).
func embeddedMigrations(t *testing.T) []migrations.Migration {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	return all
}

// The store applies each migration through apply, its Report point: with an observer set,
// applying the set's first migration gives exactly one run, naming the store's database, the
// migration's version and name, a start within the call and not failed, and applying it again,
// where the database records it, gives none more; with none set it gives none, so an observer set
// afterwards finds nothing of it, and the migration is still recorded.
func TestApplyReportsTheOneMigrationItApplies(t *testing.T) {
	// Not parallel: migrationtime.Observe sets the process's one observer.
	testDSN(t)
	ctx := context.Background()
	first := embeddedMigrations(t)[0]
	t.Run("with an observer", func(t *testing.T) {
		store := emptyStore(t)
		database := store.pool.Config().ConnConfig.Database
		runs := observedRuns(t, database)
		before := time.Now()
		ran, err := store.apply(ctx, first)
		after := time.Now()
		if err != nil || !ran {
			t.Fatalf("apply %s = %t, %v; want it applied", first.Name, ran, err)
		}
		got := runs()
		if len(got) != 1 {
			t.Fatalf("%d runs reported for %s, want exactly one: %+v", len(got), first.Name, got)
		}
		run := got[0]
		if run.Database != database || run.Version != int64(first.Version) || run.Name != first.Name || run.Failed {
			t.Errorf("run = %+v, want database %s, version %d, name %s, not failed", run, database, first.Version, first.Name)
		}
		if run.Start.Before(before) || run.Start.After(after) || run.Seconds < 0 || run.Seconds > after.Sub(before).Seconds() {
			t.Errorf("run started at %s and took %gs, want a start and a time inside the call (%s to %s)", run.Start, run.Seconds, before, after)
		}
		if ran, err := store.apply(ctx, first); err != nil || ran {
			t.Fatalf("apply %s a second time = %t, %v; want it found recorded and not run", first.Name, ran, err)
		}
		if got := runs(); len(got) != 1 {
			t.Errorf("runs after applying the recorded %s again = %+v, want the one of its first apply alone", first.Name, got)
		}
	})
	t.Run("with none", func(t *testing.T) {
		store := emptyStore(t)
		unobserved(t)
		if ran, err := store.apply(ctx, first); err != nil || !ran {
			t.Fatalf("apply %s with no observer = %t, %v; want it applied", first.Name, ran, err)
		}
		if got := observedRuns(t, store.pool.Config().ConnConfig.Database)(); len(got) != 0 {
			t.Errorf("an observer set after the migration was given %+v, want nothing: a report with no observer is dropped", got)
		}
		if got := schemaVersionRows(t, store); !slices.Equal(got, []int{first.Version}) {
			t.Errorf("schema_version records %v with no observer, want %d alone", got, first.Version)
		}
	})
}

// Migrate reports each migration it applies once, through apply: on a database that every
// embedded migration but the last two already migrated (migrateThrough, before the observer is
// set), Migrate with an observer set gives exactly one run for each of the two, in version order,
// naming the database, and a second Migrate, which finds both recorded, gives none more; with none
// set, an observer set afterwards finds nothing of them.
func TestMigrateReportsEachMigrationItApplies(t *testing.T) {
	// Not parallel: migrationtime.Observe sets the process's one observer.
	testDSN(t)
	ctx := context.Background()
	all := embeddedMigrations(t)
	last := all[len(all)-2:]
	t.Run("with an observer", func(t *testing.T) {
		store := emptyStore(t)
		migrateThrough(t, store, all[len(all)-3].Version)
		database := store.pool.Config().ConnConfig.Database
		runs := observedRuns(t, database)
		if applied, err := store.Migrate(ctx); err != nil || applied != len(last) {
			t.Fatalf("Migrate = %d, %v; want the %d migrations above the ones migrateThrough applied", applied, err, len(last))
		}
		got := runs()
		if len(got) != len(last) {
			t.Fatalf("%d runs reported, want one for each of the %d migrations Migrate applied: %+v", len(got), len(last), got)
		}
		for i, migration := range last {
			if run := got[i]; run.Database != database || run.Version != int64(migration.Version) || run.Name != migration.Name || run.Failed {
				t.Errorf("run %d = %+v, want database %s, version %d, name %s, not failed", i, run, database, migration.Version, migration.Name)
			}
		}
		if applied, err := store.Migrate(ctx); err != nil || applied != 0 {
			t.Fatalf("a second Migrate = %d, %v; want nothing applied", applied, err)
		}
		if got := runs(); len(got) != len(last) {
			t.Errorf("runs after a second Migrate = %+v, want only the %d of the first: a recorded migration is not reported", got, len(last))
		}
	})
	t.Run("with none", func(t *testing.T) {
		store := emptyStore(t)
		migrateThrough(t, store, all[len(all)-3].Version)
		unobserved(t)
		if applied, err := store.Migrate(ctx); err != nil || applied != len(last) {
			t.Fatalf("Migrate with no observer = %d, %v; want the %d migrations above the ones migrateThrough applied", applied, err, len(last))
		}
		if got := observedRuns(t, store.pool.Config().ConnConfig.Database)(); len(got) != 0 {
			t.Errorf("an observer set after Migrate was given %+v, want nothing: a report with no observer is dropped", got)
		}
	})
}

// The Report point's reporting helper, called as apply calls it (a live connection, a migration
// and its start) with no observer set, as in every production process, allocates nothing: it asks
// migrationtime.Observed before it reads the connection's configuration, which pgx answers with a
// copy, or builds a run.
func TestReportingAMigrationWithNoObserverAllocatesNothing(t *testing.T) {
	// Not parallel: migrationtime.Observe clears the process's one observer.
	ctx := context.Background()
	store := emptyStore(t)
	conn, err := store.pool.pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	t.Cleanup(conn.Release)
	if err := conn.Ping(ctx); err != nil {
		t.Fatalf("the acquired connection does not answer: %v", err)
	}
	unobserved(t)
	migration := migrations.Migration{Version: migrations.StepRecordsRollForward, Name: "20261117064152_step_starts_roll_forward.up.sql", SQL: "select 1"}
	start := time.Now()
	if allocs := testing.AllocsPerRun(1000, func() { reportMigration(conn, migration, start, nil) }); allocs != 0 {
		t.Fatalf("reportMigration with no observer set allocates %g times a call, want 0", allocs)
	}
}

// The observer changes nothing apply does: applying the set's first three migrations, then a
// planted migration that fails, on a database of its own with an observer set and on another with
// none, sends the same number of statements on the store's pool (statementTracer), leaves the same
// version rows in the same order, and fails the planted migration with the same error, writing no
// row of it. With the observer set it is given one run for each, the planted one last and failed.
func TestApplyDoesTheSameWorkWhetherObservedOrNot(t *testing.T) {
	// Not parallel: migrationtime.Observe sets the process's one observer.
	testDSN(t)
	all := embeddedMigrations(t)
	applied := all[:3]
	planted := migrations.Migration{Version: all[3].Version, Name: "planted_failure.up.sql", SQL: "select * from m3f_no_such_table"}
	type work struct {
		statements, failedStatements int64
		versions                     []int
		failure                      string
	}
	apply := func(t *testing.T, observe bool) work {
		ctx := context.Background()
		base := emptyStore(t)
		database := base.pool.Config().ConnConfig.Database
		runs := func() []migrationtime.Run { return nil }
		if observe {
			runs = observedRuns(t, database)
		} else {
			unobserved(t)
		}
		tracer := &statementTracer{}
		store := statementTracedStore(t, base, tracer)
		before := tracer.sent.Load()
		for _, migration := range applied {
			if ran, err := store.apply(ctx, migration); err != nil || !ran {
				t.Fatalf("apply %s = %t, %v; want it applied", migration.Name, ran, err)
			}
		}
		var done work
		done.statements = tracer.sent.Load() - before
		ran, err := store.apply(ctx, planted)
		if err == nil || ran {
			t.Fatalf("the planted migration %s = %t, %v; want it failed", planted.Name, ran, err)
		}
		done.failedStatements = tracer.sent.Load() - before - done.statements
		done.failure = err.Error()
		done.versions = schemaVersionRows(t, store)
		if observe {
			got := runs()
			if len(got) != len(applied)+1 || !got[len(got)-1].Failed || got[len(got)-1].Version != int64(planted.Version) {
				t.Errorf("runs reported = %+v, want one for each of the %d migrations, the planted one last and failed", got, len(applied)+1)
			}
		}
		return done
	}
	var observed, unobservedWork work
	t.Run("observed", func(t *testing.T) { observed = apply(t, true) })
	t.Run("unobserved", func(t *testing.T) { unobservedWork = apply(t, false) })
	if t.Failed() {
		return
	}
	if observed.statements != unobservedWork.statements || observed.failedStatements != unobservedWork.failedStatements {
		t.Errorf("statements sent: %d and %d for the planted one observed, %d and %d unobserved; want the same",
			observed.statements, observed.failedStatements, unobservedWork.statements, unobservedWork.failedStatements)
	}
	want := make([]int, len(applied))
	for i, migration := range applied {
		want[i] = migration.Version
	}
	if !slices.Equal(observed.versions, want) || !slices.Equal(unobservedWork.versions, want) {
		t.Errorf("schema_version records %v observed and %v unobserved, want %v both ways and no row of the planted migration", observed.versions, unobservedWork.versions, want)
	}
	if observed.failure != unobservedWork.failure {
		t.Errorf("the planted migration failed with %q observed and %q unobserved, want one error", observed.failure, unobservedWork.failure)
	}
	t.Logf("%d statements for %d migrations and %d for the planted one, both ways; it failed with %s", observed.statements, len(applied), observed.failedStatements, observed.failure)
}
