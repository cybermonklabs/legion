package pg

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	guardMarksVersion    = 29991231235955
	guardedFirstVersion  = 29991231235957
	guardedSecondVersion = 29991231235958
)

func guardedSet(t *testing.T) []migrations.Migration {
	t.Helper()
	return append(slices.Clone(firstMigrations(t)),
		migrations.Migration{Version: guardedFirstVersion, Name: "29991231235957_guarded_first.up.sql",
			SQL: "create table guarded_first (id integer)"},
		migrations.Migration{Version: guardedSecondVersion, Name: "29991231235958_guarded_second.up.sql",
			SQL: "create table guarded_second (id integer)"})
}

func versionsOf(set []migrations.Migration) []int {
	versions := make([]int, len(set))
	for i, migration := range set {
		versions[i] = migration.Version
	}
	return versions
}

func recordedBy(ctx context.Context, t *testing.T, pool *Pool) []int {
	t.Helper()
	rows, err := pool.QueryText(ctx, "select version::bigint from schema_version order by version")
	if err != nil {
		t.Fatalf("read schema_version: %v", err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read schema_version: %v", err)
	}
	return recorded
}

func relationMissing(ctx context.Context, t *testing.T, pool *Pool, name string) bool {
	t.Helper()
	var missing bool
	if err := pool.QueryRowText(ctx, "select to_regclass('"+name+"') is null").Scan(&missing); err != nil {
		t.Fatalf("look for %s: %v", name, err)
	}
	return missing
}

// An error the per-version guard answers rolls back that version's transaction, so the version's
// SQL is unapplied and its row unrecorded, and stops the loop before every later version.
func TestAMigrationGuardsErrorLeavesItsVersionUnappliedAndUnrecorded(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	set := guardedSet(t)
	base := set[:len(set)-2]
	pool := migratorPool(t, testdb.Database(t, "legion_pg_guard_refused"), "", "read committed")
	refused := errors.New("the guard held this version back")
	var asked []int

	applied, err := pool.MigrateGuarded(ctx, set, func(ctx context.Context, tx *MigrationTx, version int) error {
		asked = append(asked, version)
		if version == guardedFirstVersion {
			return refused
		}
		return nil
	})

	if !errors.Is(err, refused) {
		t.Fatalf("MigrateGuarded under a guard that held a version back applied %d, %v; want the guard's own error", applied, err)
	}
	if applied != len(base) {
		t.Errorf("MigrateGuarded applied %d migrations, want the %d under the version the guard held back", applied, len(base))
	}
	if want := append(versionsOf(base), guardedFirstVersion); !slices.Equal(asked, want) {
		t.Errorf("the guard was asked about %v, want %v: every pending version through the one it held back, and no later one", asked, want)
	}
	if got := recordedBy(ctx, t, pool); !slices.Equal(got, versionsOf(base)) {
		t.Errorf("schema_version records %v, want %v: the held version records nothing", got, versionsOf(base))
	}
	for _, relation := range []string{"guarded_first", "guarded_second"} {
		if !relationMissing(ctx, t, pool, relation) {
			t.Errorf("%s is in the database, want the held version's SQL and every later version's unapplied", relation)
		}
	}
}

// A guard that holds nothing back, and a nil guard, leave the loop as it was: every pending
// version applies and records, and a second run applies none.
func TestAMigrationGuardThatHoldsNothingBackAndANilGuardMigrateAsBefore(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	set := guardedSet(t)
	for _, guarded := range []bool{true, false} {
		name := "nil guard"
		if guarded {
			name = "a guard that holds nothing back"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratorPool(t, testdb.Database(t, "legion_pg_guard_clean"), "", "read committed")
			var guard MigrationGuard
			var asked []int
			if guarded {
				guard = func(ctx context.Context, tx *MigrationTx, version int) error {
					asked = append(asked, version)
					return nil
				}
			}

			applied, err := pool.MigrateGuarded(ctx, set, guard)

			if err != nil || applied != len(set) {
				t.Fatalf("MigrateGuarded under %s applied %d, %v; want every one of the %d", name, applied, err, len(set))
			}
			if guarded && !slices.Equal(asked, versionsOf(set)) {
				t.Errorf("the guard was asked about %v, want every pending version %v", asked, versionsOf(set))
			}
			if got := recordedBy(ctx, t, pool); !slices.Equal(got, versionsOf(set)) {
				t.Errorf("schema_version records %v, want %v", got, versionsOf(set))
			}
			for _, relation := range []string{"guarded_first", "guarded_second"} {
				if relationMissing(ctx, t, pool, relation) {
					t.Errorf("%s is not in the database, want every version's SQL applied", relation)
				}
			}
			again, err := pool.MigrateGuarded(ctx, set, guard)
			if err != nil || again != 0 {
				t.Errorf("a second MigrateGuarded applied %d, %v; want none", again, err)
			}
		})
	}
}

const advisoryLocksOfThisBackend = `select coalesce(string_agg(classid::text || '/' || objid::text || '/' || objsubid::text, ' ' order by classid, objid, objsubid), '')
	from pg_locks where locktype = 'advisory' and pid = pg_backend_pid() and granted`

func migrationLockAsHeld(ctx context.Context, t *testing.T, pool *Pool) string {
	t.Helper()
	var held string
	err := TransactRaw(ctx, begins{pool}, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
		if err := TakeLock(ctx, tx, KeyMigrate); err != nil {
			return err
		}
		return tx.QueryRow(ctx, advisoryLocksOfThisBackend).Scan(&held)
	})
	if err != nil {
		t.Fatalf("read the migration lock as a transaction that takes it holds it: %v", err)
	}
	if held == "" {
		t.Fatal("a transaction that took the migration lock holds no advisory lock, so this test cannot tell whether the guard runs under it")
	}
	return held
}

// The guard runs inside the version's own migration transaction, under the migration lock: what it
// writes is rolled back with a version it holds back and committed with a version it admits, and
// the advisory locks its backend holds are the migration lock alone.
func TestAMigrationGuardRunsInsideTheMigrationLockAndTheVersionsTransaction(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	set := append(slices.Clone(firstMigrations(t)),
		migrations.Migration{Version: guardMarksVersion, Name: "29991231235955_guard_marks.up.sql",
			SQL: "create table guard_marks (version bigint primary key, locks text not null)"},
		migrations.Migration{Version: guardedFirstVersion, Name: "29991231235957_guarded_first.up.sql",
			SQL: "create table guarded_first (id integer)"})
	slices.SortFunc(set, func(a, b migrations.Migration) int { return a.Version - b.Version })
	pool := migratorPool(t, testdb.Database(t, "legion_pg_guard_inside"), "", "read committed")
	want := migrationLockAsHeld(ctx, t, pool)
	refused := errors.New("the guard held this version back")
	mark := func(hold bool) MigrationGuard {
		return func(ctx context.Context, tx *MigrationTx, version int) error {
			if version != guardedFirstVersion {
				return nil
			}
			var locks string
			if err := tx.QueryRow(ctx, advisoryLocksOfThisBackend).Scan(&locks); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "insert into guard_marks (version, locks) values ($1::bigint, $2)", version, locks); err != nil {
				return err
			}
			if hold {
				return refused
			}
			return nil
		}
	}

	if _, err := pool.MigrateGuarded(ctx, set, mark(true)); !errors.Is(err, refused) {
		t.Fatalf("MigrateGuarded under a guard that wrote a mark and held the version back = %v, want the guard's own error", err)
	}
	if got := recordedBy(ctx, t, pool); slices.Contains(got, guardedFirstVersion) {
		t.Fatalf("schema_version records %v, want the held version unrecorded", got)
	}
	held, err := pool.QueryText(ctx, "select version::text || ' ' || locks from guard_marks")
	if err != nil {
		t.Fatalf("read the guard's marks: %v", err)
	}
	rolled, err := pgx.CollectRows(held, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the guard's marks: %v", err)
	}
	if len(rolled) != 0 {
		t.Errorf("the guard's marks after it held the version back = %v, want none: its write rolls back with the version's transaction", rolled)
	}

	if _, err := pool.MigrateGuarded(ctx, set, mark(false)); err != nil {
		t.Fatalf("MigrateGuarded under a guard that admitted the version: %v", err)
	}
	admitted, err := pool.QueryText(ctx, "select version::text || ' ' || locks from guard_marks")
	if err != nil {
		t.Fatalf("read the guard's marks: %v", err)
	}
	marks, err := pgx.CollectRows(admitted, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the guard's marks: %v", err)
	}
	if wanted := []string{strconv.Itoa(guardedFirstVersion) + " " + want}; !slices.Equal(marks, wanted) {
		t.Errorf("the guard's marks after it admitted the version = %v, want %v: one mark committed with the version, written under the migration lock alone", marks, wanted)
	}
	if got := recordedBy(ctx, t, pool); !slices.Contains(got, guardedFirstVersion) {
		t.Errorf("schema_version records %v, want the admitted version among them", got)
	}
}
