package pg

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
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

// A view named schema_version in a schema ahead of a schema_version table is where the migrator reads
// and records versions, as an unqualified name resolves: a timestamped migration records its
// version through the view and leaves the later table as it was.
func TestAViewNamedSchemaVersionAheadOfATableTakesTheVersions(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := testdb.Database(t, "legion_pg_migrate")
	setup := migratorPool(t, dsn, "", "read committed")
	for _, statement := range []string{
		"create table public.schema_version (version integer primary key)",
		"create schema ahead",
		"create table ahead.ledger (version bigint primary key)",
		"create view ahead.schema_version as select version from ahead.ledger",
	} {
		if _, err := setup.ExecText(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	set := []migrations.Migration{{
		Version: 29991231235959,
		Name:    "29991231235959_through_the_view.up.sql",
		SQL:     "create table through_the_view (id integer)",
	}}
	if n, err := migratorPool(t, dsn, "ahead, public", "read committed").Migrate(ctx, set); err != nil || n != 1 {
		t.Fatalf("migrate through the view: applied %d, %v; want 1 and no error", n, err)
	}
	rows, err := setup.QueryText(ctx, "select version from ahead.ledger order by version")
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil || !slices.Equal(ledger, []int{29991231235959}) {
		t.Errorf("the view's table records %v (%v), want the migration's version", ledger, err)
	}
	var later string
	var held int
	if err := setup.QueryRowText(ctx, `select data_type, (select count(*) from public.schema_version)
		from information_schema.columns
		where table_schema = 'public' and table_name = 'schema_version' and column_name = 'version'`).Scan(&later, &held); err != nil {
		t.Fatal(err)
	}
	if later != "integer" || held != 0 {
		t.Errorf("the later table public.schema_version holds %d rows and its version column is %s; want it left empty and integer", held, later)
	}
}

func TestMigrateCountsOnlyNewlyRecordedVersions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		recoveryRecorded bool
		want             int
	}{
		{name: "first application", want: 2},
		{name: "recovery already recorded", recoveryRecorded: true, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			dsn := testdb.Database(t, "legion_pg_migrate")
			pool := migratorPool(t, dsn, "", "read committed")
			base := firstMigrations(t)
			if n, err := pool.Migrate(ctx, base); err != nil || n != len(base) {
				t.Fatalf("migrate an empty database: applied %d, %v; want %d", n, err, len(base))
			}
			set := migrationsWithSatisfiedVersion()
			if tc.recoveryRecorded {
				if n, err := pool.Migrate(ctx, set[1:]); err != nil || n != 1 {
					t.Fatalf("record recovery before the roll forward: applied %d, %v; want 1", n, err)
				}
			}
			if n, err := pool.Migrate(ctx, set[:1]); err != nil || n != tc.want {
				t.Fatalf("migrate: recorded %d versions, %v; want %d", n, err, tc.want)
			}
			wantRecorded(ctx, t, 0, pool, slices.Concat(base, set))
			if n, err := pool.Migrate(ctx, set); err != nil || n != 0 {
				t.Fatalf("migrate again: recorded %d versions, %v; want 0", n, err)
			}
		})
	}
}

func TestConcurrentMigratesCountBothVersionsForOneCaller(t *testing.T) {
	t.Parallel()
	base := firstMigrations(t)
	set := migrationsWithSatisfiedVersion()
	for _, isolation := range migrateIsolations {
		t.Run(isolation, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			dsn := testdb.Database(t, "legion_pg_migrate")
			setup := migratorPool(t, dsn, "", isolation)
			if n, err := setup.Migrate(ctx, base); err != nil || n != len(base) {
				t.Fatalf("migrate an empty database: applied %d, %v; want %d", n, err, len(base))
			}
			if _, err := setup.ExecText(ctx, "create schema ahead"); err != nil {
				t.Fatal(err)
			}
			applied := migrateCountsAtOnce(ctx, t, 0, dsn, "ahead, public", isolation, set[:1])
			slices.Sort(applied[:])
			if want := [migrators]int{migrators - 1: 2}; applied != want {
				t.Errorf("versions recorded by the concurrent callers = %v, want %v", applied, want)
			}
			wantRecorded(ctx, t, 0, setup, slices.Concat(base, set))
		})
	}
}

func migrationsWithSatisfiedVersion() []migrations.Migration {
	return []migrations.Migration{
		{
			Version:          2999,
			Name:             "2999_preserve.up.sql",
			SQL:              "create table preserving_migration (id integer)",
			SatisfiesVersion: 29991231235959,
		},
		{
			Version: 29991231235959,
			Name:    "29991231235959_recover.up.sql",
			SQL:     "create table recovery_migration (id integer)",
		},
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
	total := 0
	for _, count := range migrateCountsAtOnce(ctx, t, round, dsn, searchPath, isolation, set) {
		total += count
	}
	return total
}

func migrateCountsAtOnce(ctx context.Context, t *testing.T, round int, dsn, searchPath, isolation string, set []migrations.Migration) [migrators]int {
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
	for i := range migrators {
		if errs[i] != nil {
			t.Errorf("round %d, process %d: %v", round, i, errs[i])
		}
	}
	return applied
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

// A warning that a migration raises reaches the daemon's log under the migration's file name. A notice of the migration
// and a warning of any other statement do not.
func TestMigrateLogsTheWarningsOfAMigrationAlone(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	var logged bytes.Buffer
	pool, err := Open(ctx, testdb.Database(t, "legion_pg_migrate"), WithLog(slog.New(slog.NewTextHandler(&logged, nil))))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	pool.UseProject("LEGION")
	warn := func(level, text string) string {
		return "do $$ begin raise " + level + " '" + text + "'; end $$"
	}
	set := append(firstMigrations(t), migrations.Migration{
		Version: 29991231235958,
		Name:    "29991231235958_counts.up.sql",
		SQL:     warn("warning", "removed 3 rows") + "; " + warn("notice", "a notice"),
	}, migrations.Migration{
		Version: 29991231235959,
		Name:    "29991231235959_silent.up.sql",
		SQL:     "select 1",
	})
	if _, err := pool.Migrate(ctx, set); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecText(ctx, warn("warning", "another statement")); err != nil {
		t.Fatal(err)
	}
	log := logged.String()
	if strings.Count(log, "\n") != 1 || !strings.Contains(log, "level=WARN") ||
		!strings.Contains(log, "migration=29991231235958_counts.up.sql") || !strings.Contains(log, `warning="removed 3 rows"`) {
		t.Fatalf("the daemon logged %q, want one warning that names the migration and its words", log)
	}
}
