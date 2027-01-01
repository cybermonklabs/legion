package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

// withdrawn78 is the identity a database that legion-envoy-v65.8.0 through v67.4.1 migrated
// records for version 78 (withdrawnVersion).
var withdrawn78 = pgmigrate.Identity{Name: "0078_numbered_oauth_uses.up.sql", Checksum: "03fb540c6917d00a0482f2f9bc50cc0ecf8d7dfa96ebd27f34c7a9ca3dba3dbf"}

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
	budget, above := -1, -1
	for i, migration := range shipped {
		want[i] = migration.Version
		if strings.HasSuffix(migration.Name, "_ordinary_grade_budget.up.sql") {
			budget = i
		}
		if above < 0 && migration.Version > withdrawnVersion {
			above = i
		}
	}
	if slices.Contains(want, withdrawnVersion) || !slices.Contains(want, withdrawnVersion-1) || budget < 0 || above < 0 {
		t.Fatalf("UNKNOWN: the shipped set's versions %v do not skip %d after %d, or it holds no budget migration, so this test checks nothing", want, withdrawnVersion, withdrawnVersion-1)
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
		_, stem, _ := strings.Cut(shipped[budget].Name, "_")
		name := fmt.Sprintf("%04d_%s", withdrawnVersion, stem)
		renamed := shippedSet(t, func(version int) bool { return version < withdrawnVersion })
		renamed["migrations/"+name] = shippedSet(t, func(version int) bool { return version == shipped[budget].Version })["migrations/"+shipped[budget].Name]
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
		wantWith78 := slices.Insert(slices.Clone(want), above, withdrawnVersion)
		if got := recorded(t, s); !slices.Equal(got, wantWith78) {
			t.Errorf("%s records %v; want %v", versionTable, got, wantWith78)
		}
		if result := check(t, s, "after the migration"); result.OK() || len(result.Refusals) != 0 || !slices.Equal(result.NoFile, []int{withdrawnVersion}) || result.Matching != len(want) || len(result.Pending) != 0 {
			t.Errorf("after the migration: ok %v, refusals %v, no file %v, %d matching, pending %v; want not ok for version 78 alone, which has no file, no refusal, all %d files matching and none pending",
				result.OK(), result.Refusals, result.NoFile, result.Matching, result.Pending, len(want))
		}
	})
}
