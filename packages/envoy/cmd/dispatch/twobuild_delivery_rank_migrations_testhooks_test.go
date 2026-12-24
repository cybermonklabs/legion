//go:build twobuild && testhooks

package main

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func migrateAllButDeliveryRank(t *testing.T, url string) error {
	t.Helper()
	set := deliveryRankMigrationFiles(t)
	for _, name := range deliveryRankForwardFiles {
		delete(set, name)
	}
	ctx := context.Background()
	database, err := store.Open(ctx, url)
	if err != nil {
		return err
	}
	defer database.Pool.Close()
	database.SetLockingDeadlineForTest(clock.DeadlineAt(testwait.MainGiveUpAt()))
	return database.MigrateSet(ctx, set)
}

func runDeliveryRankMigrationsHoldingProjects(t *testing.T, database *store.Store, set fs.FS) error {
	t.Helper()
	database.SetLockingRetryBudgetForTest(time.Second)
	holder := holdInTransaction(t, database, "lock table projects in exclusive mode")
	pid := holder.Conn().PgConn().PID()
	ctx := testwait.Context(t)
	err := database.MigrateSet(ctx, set)
	var held bool
	if read := holder.QueryRow(ctx, `select exists (
		select from pg_locks where pid = pg_backend_pid() and locktype = 'relation'
			and relation = 'projects'::regclass and mode = 'ExclusiveLock' and granted
			and database = (select oid from pg_database where datname = current_database())
	)`).Scan(&held); read != nil {
		t.Fatalf("read the projects lock after the migration runner returned: %v", read)
	}
	if !held {
		t.Fatalf("session %d no longer holds projects EXCLUSIVE after the migration runner returned", pid)
	}
	t.Logf("the store migration runner returned while session %d still held projects EXCLUSIVE: %v", pid, err)
	release(t, holder)
	return err
}

func proveDeliveryRankMigrationLocks(t *testing.T, earlier previousBuild) {
	t.Helper()
	database := storetest.OpenFrom(t, "delivery-rank locks after "+earlier.commit, func(url string) error {
		migrateInOrder(t, url, laneStep{earlier.executable(), "boot"})
		return migrateAllButDeliveryRank(t, url)
	})
	forward := deliveryRankForwardMigrations(t, loadStoreMigrations(t))
	requireDeliveryRankMigrationRecords(t, database, forward, false)
	risks := deliveryRankForwardRisks(t, database.Pool, forward)
	if err := runDeliveryRankMigrationsHoldingProjects(t, database, deliveryRankMigrationFiles(t)); err != nil {
		t.Fatalf("a pending delivery-rank migration waited on projects EXCLUSIVE: %v", err)
	}
	requireDeliveryRankMigrationRecords(t, database, forward, true)
	for i, migration := range forward {
		if len(risks[i]) != 0 {
			t.Fatalf("forward file %s can lock projects above ACCESS SHARE through %v, even when the fixture writes no row", migration.Name, risks[i])
		}
		t.Logf("pending forward file %s has no non-read projects or foreign-key-table use and was applied under projects EXCLUSIVE", migration.Name)
	}
}

func deliveryRankPendingFixture(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.OpenFrom(t, "delivery-rank controls before the additions", func(url string) error {
		return migrateAllButDeliveryRank(t, url)
	})
	var projects int
	if err := database.Pool.QueryRow(t.Context(), "select count(*) from projects").Scan(&projects); err != nil {
		t.Fatal(err)
	}
	if projects != 0 {
		t.Fatalf("the control fixture has %d projects, want none so data-dependent writes are not exercised", projects)
	}
	return database
}

func deliveryRankControl(t *testing.T, added string) (*store.Store, fs.FS, []pgmigrate.Migration) {
	t.Helper()
	database := deliveryRankPendingFixture(t)
	set := deliveryRankMigrationFiles(t)
	name := deliveryRankForwardFiles[0]
	set[name] = &fstest.MapFile{Data: append(set[name].Data, added...)}
	all, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	forward := deliveryRankForwardMigrations(t, all)
	requireDeliveryRankMigrationRecords(t, database, forward, false)
	return database, set, forward
}

func TestTheDeliveryRankMigrationRunnerControlNamesTheProjectsLock(t *testing.T) {
	t.Parallel()
	database, set, forward := deliveryRankControl(t, "\nalter table projects add column delivery_rank_lock_control boolean;\n")
	err := runDeliveryRankMigrationsHoldingProjects(t, database, set)
	var timeout *pgmigrate.LockTimeoutError
	if !errors.As(err, &timeout) || timeout.Migration != forward[0].Name || timeout.Wait == nil || timeout.Wait.LockType != "relation" || timeout.Wait.Object != "projects" {
		t.Fatalf("the altered forward migration returned %v, want a typed LockTimeoutError whose Wait names projects", err)
	}
	wantTimeout := pgmigrate.LockTimeout
	if timeout.FirstLock {
		wantTimeout = pgmigrate.FirstLockTimeout
	}
	if timeout.Timeout != wantTimeout {
		t.Fatalf("the control shortened lock_timeout to %s, want production's %s", timeout.Timeout, wantTimeout)
	}
	requireDeliveryRankMigrationRecords(t, database, forward, false)
	t.Logf("the altered forward migration was refused by the same store runner with its typed projects lock timeout: %v", err)
}

func TestTheDeliveryRankForwardReadFindsAConditionalProjectsWrite(t *testing.T) {
	t.Parallel()
	checkDeliveryRankForwardReadControl(t, `
do $control$
begin
  if exists (select from projects) then
    update projects set name = name;
  end if;
end
$control$;
`, "projects")
}

func TestTheDeliveryRankForwardReadFindsAZeroRowForeignKeyWrite(t *testing.T) {
	t.Parallel()
	checkDeliveryRankForwardReadControl(t, `
insert into project_controllers (project_key) select key from projects where false;
`, "project_controllers")
}

func checkDeliveryRankForwardReadControl(t *testing.T, added, wantRisk string) {
	t.Helper()
	database, set, forward := deliveryRankControl(t, added)
	risks := deliveryRankForwardRisks(t, database.Pool, forward[:1])
	if err := runDeliveryRankMigrationsHoldingProjects(t, database, set); err != nil {
		t.Fatalf("the empty-fixture runner caught the %s control (%v); it must pass so the forward-file read is needed", wantRisk, err)
	}
	requireDeliveryRankMigrationRecords(t, database, forward, true)
	if !slices.Contains(risks[0], wantRisk) {
		t.Fatalf("the runner applied the %s control on an empty fixture, but the forward-file read before it found %v, want %s", wantRisk, risks[0], wantRisk)
	}
	t.Logf("the runner applied the control on an empty fixture, but the forward-file read before it found its possible projects lock through %s", wantRisk)
}
