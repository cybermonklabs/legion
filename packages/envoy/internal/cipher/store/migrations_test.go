package store

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

func TestProofTablesAreLoggedAndNoTableIsUnlogged(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t)
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	prefix := fstest.MapFS{}
	seen := map[string]bool{"proof_jtis": false, "oauth_dpop_proofs": false}
	for _, migration := range migrations {
		t.Run(migration.Name, func(t *testing.T) {
			prefix["migrations/"+migration.Name] = &fstest.MapFile{Data: []byte(migration.SQL)}
			if err := s.migrate(ctx, prefix); err != nil {
				t.Fatalf("apply migration prefix: %v", err)
			}
			tables, err := loggedTables(ctx, s)
			if err != nil {
				t.Fatal(err)
			}
			for name, existed := range seen {
				_, exists := tables[name]
				if existed && !exists {
					t.Fatalf("migration removed replay table %s", name)
				}
				if exists {
					seen[name] = true
				}
			}
		})
		if t.Failed() {
			return
		}
	}
	for name, exists := range seen {
		if !exists {
			t.Errorf("no migration created replay table %s", name)
		}
	}
}

func loggedTables(ctx context.Context, s *Store) (map[string]string, error) {
	rows, err := s.Pool.Query(ctx, `
		select case when n.nspname = current_schema() then c.relname::text
		            else n.nspname || '.' || c.relname end,
		       c.relpersistence::text
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname not in ('pg_catalog', 'information_schema')
		  and n.nspname !~ '^pg_toast' and n.nspname !~ '^pg_temp_'
		  and c.relkind in ('r', 'p')
		order by n.nspname, c.relname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tables := map[string]string{}
	for rows.Next() {
		var name, persistence string
		if err := rows.Scan(&name, &persistence); err != nil {
			return nil, err
		}
		tables[name] = persistence
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for name, persistence := range tables {
		if persistence != "p" {
			return tables, fmt.Errorf("table %s has relpersistence %q, want logged", name, persistence)
		}
	}
	return tables, nil
}

// Version 78 is 0078_numbered_oauth_uses, which the eleven releases legion-envoy-v65.8.0 through
// v67.4.1 shipped, each with the same file, and cybermonklabs/legion#18103 withdrew. A database those
// releases migrated records it as withdrawn78 and refuses any other file of version 78, so the
// version stays taken (pgmigrate's cmd/edited-migrations names it too) and the set goes on at 79.
// legion-envoy-v64.9.0 and v65.7.0 end at 77.
const withdrawnVersion = 78

var withdrawn78 = pgmigrate.Identity{Name: "0078_numbered_oauth_uses.up.sql", Checksum: "03fb540c6917d00a0482f2f9bc50cc0ecf8d7dfa96ebd27f34c7a9ca3dba3dbf"}

func TestMigrationVersionsRunOneToNWithVersion78Taken(t *testing.T) {
	t.Parallel()
	if err := pgmigratetest.CheckNumberedOneToN(migrationFiles, "migrations", withdrawnVersion); err != nil {
		t.Fatalf("the shipped set: %v", err)
	}
	set := shippedSet(t, func(int) bool { return true })
	if err := pgmigratetest.CheckNumberedOneToN(set, "migrations"); err == nil || !strings.Contains(err.Error(), "is numbered 79 where 78 comes next") {
		t.Errorf("control, the shipped set with no version withdrawn: %v; want the gap at 78 refused", err)
	}
	set["migrations/0078_another.up.sql"] = &fstest.MapFile{Data: []byte("select 78")}
	if err := pgmigratetest.CheckNumberedOneToN(set, "migrations", withdrawnVersion); err == nil || !strings.Contains(err.Error(), "0078_another.up.sql is numbered 78, which stays taken") {
		t.Errorf("control, a file of version 78: %v; want it refused", err)
	}
}

// The shipped set, whose versions skip 78, migrates each database a release leaves: an empty one, one
// at 77 as legion-envoy-v64.9.0 and v65.7.0 leave it, and one that records version 78 as the releases
// legion-envoy-v65.8.0 through v67.4.1 leave it. On that last one, the control gives the budget
// migration version 78 and sees the database refuse it.
func TestTheShippedSetMigratesEachDatabaseAcrossTheWithdrawnVersion78(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	shipped, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the shipped set: %v", err)
	}
	want := make([]int, len(shipped))
	budget := -1
	for i, migration := range shipped {
		want[i] = migration.Version
		if migration.Version == withdrawnVersion+1 {
			budget = i
		}
	}
	if slices.Contains(want, withdrawnVersion) || !slices.Contains(want, withdrawnVersion-1) || budget < 0 {
		t.Fatalf("UNKNOWN: the shipped set's versions %v do not skip %d between %d and %d, so this test checks nothing", want, withdrawnVersion, withdrawnVersion-1, withdrawnVersion+1)
	}
	upTo77 := func(t *testing.T) MigrationSet {
		t.Helper()
		return MigrationSet{Files: shippedSet(t, func(version int) bool { return version < withdrawnVersion }), Table: versionTable, Earlier: earlierTexts}
	}
	recorded := func(t *testing.T, s *Store) []int {
		t.Helper()
		rows, err := s.Pool.Query(ctx, "select version from "+versionTable+" order by version")
		if err != nil {
			t.Fatalf("read %s: %v", versionTable, err)
		}
		versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			t.Fatalf("read %s: %v", versionTable, err)
		}
		return versions
	}
	check := func(t *testing.T, s *Store, stage string) *pgmigrate.VersionCheck {
		t.Helper()
		result, err := s.CheckVersions(ctx)
		if err != nil {
			t.Fatalf("%s: check the versions: %v", stage, err)
		}
		var report strings.Builder
		result.Write(&report)
		t.Logf("%s:\n%s", stage, report.String())
		return result
	}

	t.Run("an empty database", func(t *testing.T) {
		s := emptySchemaStore(t)
		if err := s.Migrate(ctx); err != nil {
			t.Fatalf("migrate an empty database: %v", err)
		}
		if got := recorded(t, s); !slices.Equal(got, want) {
			t.Errorf("%s records %v; want %v", versionTable, got, want)
		}
		if result := check(t, s, "after the migration"); !result.OK() || result.Matching != len(want) || len(result.Pending) != 0 {
			t.Errorf("after the migration: ok %v, %d matching, pending %v; want ok, all %d matching, none pending", result.OK(), result.Matching, result.Pending, len(want))
		}
	})

	t.Run("a database at 77, as legion-envoy-v64.9.0 and v65.7.0 leave it", func(t *testing.T) {
		s := emptySchemaStore(t)
		if err := s.MigrateSet(ctx, upTo77(t)); err != nil {
			t.Fatalf("migrate the set to 77: %v", err)
		}
		before := check(t, s, "at 77")
		if !before.OK() || before.Matching != withdrawnVersion-1 || len(before.Pending) != len(want)-(withdrawnVersion-1) {
			t.Errorf("at 77: ok %v, %d matching, pending %v; want ok, 77 matching and the %d files above 77 pending", before.OK(), before.Matching, before.Pending, len(want)-(withdrawnVersion-1))
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatalf("migrate the database at 77: %v", err)
		}
		if got := recorded(t, s); !slices.Equal(got, want) {
			t.Errorf("%s records %v; want %v", versionTable, got, want)
		}
		if after := check(t, s, "after the migration"); !after.OK() || after.Matching != len(want) || len(after.Pending) != 0 {
			t.Errorf("after the migration: ok %v, %d matching, pending %v; want ok, all %d matching, none pending", after.OK(), after.Matching, after.Pending, len(want))
		}
	})

	t.Run("a database that records version 78, as legion-envoy-v65.8.0 through v67.4.1 leave it", func(t *testing.T) {
		s := emptySchemaStore(t)
		if err := s.MigrateSet(ctx, upTo77(t)); err != nil {
			t.Fatalf("migrate the set to 77: %v", err)
		}
		if _, err := s.Pool.Exec(ctx, "insert into "+versionTable+" (version, name, checksum, applied_checksum) values ($1, $2, $3, $3)",
			withdrawnVersion, withdrawn78.Name, withdrawn78.Checksum); err != nil {
			t.Fatalf("record version 78 as those releases do: %v", err)
		}
		name := fmt.Sprintf("%04d%s", withdrawnVersion, strings.TrimPrefix(shipped[budget].Name, fmt.Sprintf("%04d", withdrawnVersion+1)))
		renamed := shippedSet(t, func(version int) bool { return version < withdrawnVersion })
		renamed["migrations/"+name] = shippedSet(t, func(version int) bool { return version == withdrawnVersion+1 })["migrations/"+shipped[budget].Name]
		err := s.MigrateSet(ctx, MigrationSet{Files: renamed, Table: versionTable, Earlier: earlierTexts})
		if err == nil || !strings.Contains(err.Error(), "version 78 is recorded as "+withdrawn78.String()+", and this build's file of version 78 is "+name) {
			t.Fatalf("control, %s over that database: %v; want version 78 refused, naming both files", name, err)
		}
		if tables := existingTables(t, s, "ordinary_grade_budgets"); len(tables) != 0 {
			t.Fatalf("control: the refused migration made %v", tables)
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatalf("migrate the database that records version 78: %v", err)
		}
		wantWith78 := slices.Insert(slices.Clone(want), budget, withdrawnVersion)
		if got := recorded(t, s); !slices.Equal(got, wantWith78) {
			t.Errorf("%s records %v; want %v", versionTable, got, wantWith78)
		}
		if result := check(t, s, "after the migration"); result.OK() || len(result.Refusals) != 0 || !slices.Equal(result.NoFile, []int{withdrawnVersion}) || result.Matching != len(want) || len(result.Pending) != 0 {
			t.Errorf("after the migration: ok %v, refusals %v, no file %v, %d matching, pending %v; want not ok for version 78 alone, which has no file, no refusal, all %d files matching and none pending",
				result.OK(), result.Refusals, result.NoFile, result.Matching, result.Pending, len(want))
		}
	})
}

// shippedSet copies the forward migrations of the shipped set whose version keep admits.
func shippedSet(t *testing.T, keep func(version int) bool) fstest.MapFS {
	t.Helper()
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the shipped set: %v", err)
	}
	set := fstest.MapFS{}
	for _, migration := range migrations {
		if !keep(migration.Version) {
			continue
		}
		text, err := fs.ReadFile(migrationFiles, "migrations/"+migration.Name)
		if err != nil {
			t.Fatalf("read %s: %v", migration.Name, err)
		}
		set["migrations/"+migration.Name] = &fstest.MapFile{Data: text}
	}
	return set
}
