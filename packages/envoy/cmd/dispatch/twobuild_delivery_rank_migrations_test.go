//go:build twobuild

package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

var deliveryRankForwardFiles = []string{
	"migrations/20261207062052_project_rank_orders_one_board_order.up.sql",
	"migrations/20261208135834_merge_window_stack_lending.up.sql",
}

const deliveryRankHorizon = 20261224052013

const readRoleColumnsFile = "migrations/20261224052013_dispatch_reader_columns.up.sql"

func deliveryRankMigrationFiles(t *testing.T) fstest.MapFS {
	t.Helper()
	set := fstest.MapFS{}
	for _, migration := range loadStoreMigrations(t) {
		if migration.Version > deliveryRankHorizon || migration.Baseline != nil {
			continue
		}
		set["migrations/"+migration.Name] = &fstest.MapFile{Data: []byte(migration.SQL)}
	}
	return set
}

func deliveryRankForwardMigrations(t *testing.T, all []pgmigrate.Migration) []pgmigrate.Migration {
	t.Helper()
	var forward []pgmigrate.Migration
	for _, migration := range all {
		if slices.Contains(deliveryRankForwardFiles, "migrations/"+migration.Name) {
			forward = append(forward, migration)
		}
	}
	if len(forward) != len(deliveryRankForwardFiles) {
		t.Fatalf("read %d delivery-rank forward migrations, want %d", len(forward), len(deliveryRankForwardFiles))
	}
	return forward
}

func migrateAllButDeliveryRank(t *testing.T, url string) error {
	t.Helper()
	set := deliveryRankMigrationFiles(t)
	for _, name := range append(slices.Clone(deliveryRankForwardFiles), readRoleColumnsFile) {
		if set[name] == nil {
			t.Fatalf("the embedded set holds no %s to leave out", name)
		}
		delete(set, name)
	}
	ctx := context.Background()
	database, err := store.Open(ctx, url)
	if err != nil {
		return err
	}
	defer database.Pool.Close()
	recorded, err := pgmigrate.ReadRecorded(ctx, database.Pool, "schema_migrations")
	if err != nil {
		return err
	}
	for _, row := range recorded {
		if row.Version > deliveryRankHorizon {
			return fmt.Errorf("the delivery-rank fixture records migration %d beyond its horizon %d", row.Version, deliveryRankHorizon)
		}
		if row.Version == deliveryRankHorizon {
			return fmt.Errorf("the delivery-rank fixture already records %s, which must remain pending", readRoleColumnsFile)
		}
	}
	database.SetLockingDeadlineForTest(clock.DeadlineAt(testwait.MainGiveUpAt()))
	return database.MigrateSet(ctx, set)
}

func requireDeliveryRankMigrationRecords(t *testing.T, database *store.Store, forward []pgmigrate.Migration, applied bool) {
	t.Helper()
	recorded, err := pgmigrate.ReadRecorded(t.Context(), database.Pool, "schema_migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range forward {
		at := slices.IndexFunc(recorded, func(row pgmigrate.Recorded) bool { return row.Version == migration.Version })
		if !applied {
			if at >= 0 {
				t.Fatalf("%s was already applied: the lock measurement requires it pending", migration.Name)
			}
			continue
		}
		if at < 0 || recorded[at].Unnamed || recorded[at].Identity != migration.RecordedIdentity() || recorded[at].Applied != migration.Checksum {
			t.Fatalf("the runner did not record the exact forward file %s as applied; schema_migrations: %+v", migration.Identity(), recorded)
		}
	}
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

func holdInTransaction(t *testing.T, database *store.Store, statement string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction for %q: %v", statement, err)
	}
	t.Cleanup(func() { _ = holder.Rollback(ctx) })
	if _, err := holder.Exec(ctx, statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return holder
}

func release(t *testing.T, holder pgx.Tx) {
	t.Helper()
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("end the transaction that holds the lock: %v", err)
	}
}

type projectsLockCatalog struct {
	projects    uint32
	referencing []string
}

func readProjectsLockCatalog(ctx context.Context, q pgmigrate.Querier) (projectsLockCatalog, error) {
	var catalog projectsLockCatalog
	if err := q.QueryRow(ctx, `select 'projects'::regclass::oid,
		coalesce(array_agg(distinct conrelid::regclass::text), '{}')
		from pg_constraint where contype = 'f' and confrelid = 'projects'::regclass`).Scan(&catalog.projects, &catalog.referencing); err != nil {
		return projectsLockCatalog{}, err
	}
	for i, name := range catalog.referencing {
		catalog.referencing[i] = strings.TrimPrefix(name, "public.")
	}
	return catalog, nil
}

func deliveryRankProjectsLockRisks(ctx context.Context, q pgmigrate.Querier, catalog projectsLockCatalog, sql string) ([]string, error) {
	touched := pgmigrate.TouchedTables(sql)
	var risks []string
	if slices.Contains(touched, "projects") {
		risks = append(risks, "projects")
	}
	for _, name := range catalog.referencing {
		if slices.Contains(touched, name) {
			risks = append(risks, name)
		}
	}
	first, err := pgmigrate.FirstLockTables(ctx, q, sql)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(first, func(table pgmigrate.FirstLockTable) bool { return table.OID == catalog.projects }) {
		risks = append(risks, "projects")
	}
	slices.Sort(risks)
	return slices.Compact(risks), nil
}

func deliveryRankForwardRisks(t *testing.T, q pgmigrate.Querier, forward []pgmigrate.Migration) [][]string {
	t.Helper()
	ctx := t.Context()
	catalog, err := readProjectsLockCatalog(ctx, q)
	if err != nil {
		t.Fatalf("read the tables whose foreign keys reference projects: %v", err)
	}
	risks := make([][]string, len(forward))
	for i, migration := range forward {
		if risks[i], err = deliveryRankProjectsLockRisks(ctx, q, catalog, migration.SQL); err != nil {
			t.Fatalf("read the forward file %s and its catalog dependencies: %v", migration.Name, err)
		}
	}
	return risks
}

func proveDeliveryRankMigrationLocks(t *testing.T, earlier previousBuild) {
	t.Helper()
	database := storetest.OpenFrom(t, "delivery-rank locks after "+earlier.commit, func(url string) error {
		migrateInOrder(t, url, laneStep{earlier.executable(), "boot"})
		return migrateAllButDeliveryRank(t, url)
	})
	set := deliveryRankMigrationFiles(t)
	all, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	forward := deliveryRankForwardMigrations(t, all)
	requireDeliveryRankMigrationRecords(t, database, forward, false)
	risks := deliveryRankForwardRisks(t, database.Pool, forward)
	if err := runDeliveryRankMigrationsHoldingProjects(t, database, set); err != nil {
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
