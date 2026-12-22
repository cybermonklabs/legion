//go:build twobuild

package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Only these migrations belong to the delivery-rank change. The rest of the earlier release's
// migration files must match this build's, including migrations numbered after these two.
var deliveryRankForwardFiles = []string{
	"migrations/20261207062052_project_rank_orders_one_board_order.up.sql",
	"migrations/20261208135834_merge_window_stack_lending.up.sql",
}

// deliveryRankMigrationFiles takes every up file of the store at the head from the package's
// validated disk loader, cached once per binary. MigrateSet applies those bytes, so the lock
// measurement and the forward-file read cover the same files, not a second spelling of their SQL.
// Rollback scripts are run separately by the cutover row, never by the migration runner. It takes
// no baseline, since the databases the fixture stands for applied each file.
func deliveryRankMigrationFiles(t *testing.T) fstest.MapFS {
	t.Helper()
	set := fstest.MapFS{}
	for _, migration := range loadStoreMigrations(t) {
		if migration.Baseline != nil {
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

// requireDeliveryRankMigrationRecords checks both absence before the runner and exact applied
// identities after it. A no-op runner, or an earlier build that already has the additions,
// cannot satisfy the lock measurement.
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

// holdInTransaction runs statement in a transaction of the test's own, which holds what the
// statement locks until release ends it, or the test ends.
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

// release ends holder's transaction, and with it every lock that it holds.
func release(t *testing.T, holder pgx.Tx) {
	t.Helper()
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("end the transaction that holds the lock: %v", err)
	}
}

// projectsLockCatalog is what deliveryRankProjectsLockRisks reads of the catalog: the OID of
// projects, and each table whose foreign key references projects, unqualified as TouchedTables
// names it.
type projectsLockCatalog struct {
	projects    uint32
	referencing []string
}

// readProjectsLockCatalog reads projectsLockCatalog through q in one query, so a check of several
// forward files reads the catalog once, on the database as it stands before they apply.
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

// deliveryRankProjectsLockRisks reads the repository's SQL forms with TouchedTables, which reads
// DO bodies as well as top-level statements, and FirstLockTables, which also resolves indexes and
// dropped tables' foreign keys on the database q reads as it stands before sql applies. Neither
// helper covers a row write's foreign-key effects, so this read also refuses any non-read touch of
// a table of catalog.referencing, whose foreign key references projects. That deliberately
// conservative rule does not depend on whether the fixture has a matching row. It is a check of
// these forward files, not a general SQL analyzer or a migration admission gate.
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

// deliveryRankForwardRisks judges each forward file, in order, with deliveryRankProjectsLockRisks,
// and fails the test on a read it cannot make. It reads the catalog once, before the forward files
// apply, and judges every file on it: FirstLockTables reads the database as it stands then, so its
// callers call it before the migration runner.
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
