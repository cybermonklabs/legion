package pg

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/commitfixture"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const migrateRounds, migrators = 6, 4

var migrateIsolations = []string{"read committed", "repeatable read"}

// Processes that migrate one empty database at once apply each migration once between them, with
// no error, whatever isolation the database gives a transaction by default: one that waited on the
// migration lock while another made schema_version finds that table under the lock and skips the
// versions the other recorded.
func TestConcurrentMigratesOfAnEmptyDatabaseApplyEachMigrationOnce(t *testing.T) {
	t.Parallel()
	set := firstMigrations(t)
	for _, isolation := range migrateIsolations {
		t.Run(isolation, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			for round := range migrateRounds {
				dsn := testdb.Database(t, "legion_pg_migrate")
				if applied := migrateAtOnce(ctx, t, round, dsn, "", isolation, set); applied != len(set) {
					t.Errorf("round %d: the processes applied %d migrations in all, want each of the %d once", round, applied, len(set))
				}
				check := migratorPool(t, dsn, "", isolation)
				wantRecorded(ctx, t, round, check, set)
				check.Close()
			}
		})
	}
}

// Processes whose search path puts an otherwise empty schema ahead of public, which holds
// schema_version, find that table under the migration lock as their reads and writes of it do,
// whatever isolation the database gives a transaction by default: a pending migration they contend
// for runs once between them, and the empty schema gets only the table that migration makes, never
// a schema_version or an earlier migration's table.
func TestConcurrentMigratesFindSchemaVersionThroughTheSearchPath(t *testing.T) {
	t.Parallel()
	base := firstMigrations(t)
	set := append(slices.Clone(base), migrations.Migration{
		Version: 29991231235959,
		Name:    "29991231235959_pending.up.sql",
		SQL:     "create table pending_migration (id integer)",
	})
	for _, isolation := range migrateIsolations {
		t.Run(isolation, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			for round := range migrateRounds {
				dsn := testdb.Database(t, "legion_pg_migrate")
				setup := migratorPool(t, dsn, "", isolation)
				if n, err := setup.Migrate(ctx, base); err != nil || n != len(base) {
					t.Fatalf("round %d: migrate an empty database: applied %d, %v; want %d", round, n, err, len(base))
				}
				if _, err := setup.ExecText(ctx, "create schema ahead"); err != nil {
					t.Fatal(err)
				}
				if applied := migrateAtOnce(ctx, t, round, dsn, "ahead, public", isolation, set); applied != 1 {
					t.Errorf("round %d: the processes applied %d migrations in all, want the one pending migration once", round, applied)
				}
				wantRecorded(ctx, t, round, setup, set)
				rows, err := setup.QueryText(ctx, "select tablename::text from pg_catalog.pg_tables where schemaname = 'ahead' order by 1")
				if err != nil {
					t.Fatal(err)
				}
				made, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil || !slices.Equal(made, []string{"pending_migration"}) {
					t.Errorf("round %d: tables in the schema ahead of public = %v, %v; want only the pending migration's pending_migration", round, made, err)
				}
				setup.Close()
			}
		})
	}
}

func firstMigrations(t *testing.T) []migrations.Migration {
	t.Helper()
	all, err := migrations.All()
	if err != nil || len(all) < 3 {
		t.Fatalf("the embedded migrations: %d, %v; want at least 3", len(all), err)
	}
	return all[:3]
}

func migratorPool(t *testing.T, dsn, searchPath, isolation string) *Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = 2
	config.ConnConfig.RuntimeParams["default_transaction_isolation"] = isolation
	if searchPath != "" {
		config.ConnConfig.RuntimeParams["search_path"] = searchPath
	}
	raw, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	pool := Wrap(raw)
	commitfixture.CloseAtEnd(t, pool.Close)
	return pool
}

func migrateAtOnce(ctx context.Context, t *testing.T, round int, dsn, searchPath, isolation string, set []migrations.Migration) int {
	t.Helper()
	var pools [migrators]*Pool
	for i := range migrators {
		pools[i] = migratorPool(t, dsn, searchPath, isolation)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	var applied [migrators]int
	var errs [migrators]error
	for i := range migrators {
		wg.Go(func() {
			<-start
			applied[i], errs[i] = pools[i].Migrate(ctx, set)
		})
	}
	close(start)
	wg.Wait()
	for _, pool := range pools {
		pool.Close()
	}
	total := 0
	for i := range migrators {
		if errs[i] != nil {
			t.Errorf("round %d, process %d: %v", round, i, errs[i])
		}
		total += applied[i]
	}
	return total
}

func wantRecorded(ctx context.Context, t *testing.T, round int, pool *Pool, set []migrations.Migration) {
	t.Helper()
	rows, err := pool.QueryText(ctx, "select version::bigint from public.schema_version order by version")
	if err != nil {
		t.Fatalf("round %d: read schema_version: %v", round, err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("round %d: read schema_version: %v", round, err)
	}
	want := make([]int, len(set))
	for i, m := range set {
		want[i] = m.Version
	}
	if !slices.Equal(recorded, want) {
		t.Errorf("round %d: public.schema_version records %v, want %v", round, recorded, want)
	}
}
