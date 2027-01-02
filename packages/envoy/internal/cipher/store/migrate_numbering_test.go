package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
)

// The broker's GitHub role migrations are 0093_tmux_launch_enrollment and 0094_github_role_steps,
// the next free numbers after main's 0092. A change that merges later takes the numbers after
// them, and a database can hold such a version before this change's, so it meets a lower version
// after a higher one.
var roleVersions = []int{93, 94}

var othersVersions = []int{95, 96, 97, 98, 99, 100}

// A runner applies every version its database has not recorded, whatever its number: over a gap
// below the versions it records, and when a lower version arrives after a higher one.
func TestMigrateAppliesEachVersionItHasNotRecordedWhateverItsNumber(t *testing.T) {
	ctx := context.Background()
	for _, order := range []struct {
		name          string
		first, second []int
	}{
		{"86 and 87 over a gap, then 79 to 85", []int{77, 86, 87}, []int{79, 80, 81, 82, 83, 84, 85}},
		{"79 to 85, then 86 and 87", []int{77, 79, 80, 81, 82, 83, 84, 85}, []int{86, 87}},
	} {
		t.Run(order.name, func(t *testing.T) {
			s := emptySchemaStore(t)
			if err := s.migrate(ctx, numberedSet(order.first...)); err != nil {
				t.Fatalf("apply versions %v: %v", order.first, err)
			}
			wantRecorded(t, s, order.first)
			all := append(slices.Clone(order.first), order.second...)
			for range 2 {
				if err := s.migrate(ctx, numberedSet(all...)); err != nil {
					t.Fatalf("apply versions %v after %v: %v", all, order.first, err)
				}
				wantRecorded(t, s, all)
			}
			for _, version := range all {
				if !hasTable(t, s, fmt.Sprintf("numbered_%d", version)) {
					t.Errorf("version %d is recorded but its table numbered_%d does not exist", version, version)
				}
			}
		})
	}
}

// Two files of one version stop the runner before it applies anything: else it would apply the
// first and skip the other as already applied.
func TestMigrateRefusesTwoFilesOfOneVersionAndAppliesNone(t *testing.T) {
	t.Run("a set of numbered tables", func(t *testing.T) {
		s := emptySchemaStore(t)
		set := numberedSet(77, 86, 87)
		set["migrations/0090_numbered_grade.up.sql"] = &fstest.MapFile{Data: []byte("create table numbered_grade (id integer)")}
		set["migrations/0090_numbered_tmux.up.sql"] = &fstest.MapFile{Data: []byte("create table numbered_tmux (id integer)")}
		wantShareRefusal(t, s, set, 90)
		for _, table := range []string{"numbered_77", "numbered_86", "numbered_87", "numbered_grade", "numbered_tmux", versionTable} {
			if hasTable(t, s, table) {
				t.Errorf("table %s exists after the runner refused the set", table)
			}
		}
	})
	t.Run("the shipped set and another 0090", func(t *testing.T) {
		s := emptySchemaStore(t)
		set := shippedSet(t, func(int) bool { return true })
		set["migrations/0090_numbered_other.up.sql"] = &fstest.MapFile{Data: []byte("create table numbered_other (id integer)")}
		wantShareRefusal(t, s, set, 90)
		if hasTable(t, s, versionTable) {
			t.Errorf("%s exists after the runner refused the set", versionTable)
		}
	})
}

// A database the set without the role migrations made (main's set before them) takes them on
// upgrade, and that set's runner starts again on the upgraded database (a rollback to the image
// before them), with 93 and 94 recorded and no file for either. Other changes' versions apply after
// the role migrations or before them.
func TestTheRoleMigrationsUpgradeFromAndRollBackToTheSetWithoutThem(t *testing.T) {
	ctx := context.Background()
	withoutRole := func(version int) bool { return !slices.Contains(roleVersions, version) }
	earlierFiles := shippedSet(t, withoutRole)
	earlier := MigrationSet{Files: earlierFiles, Table: versionTable, Earlier: earlierTexts}
	t.Run("upgrade, roll back, upgrade", func(t *testing.T) {
		s := emptySchemaStore(t)
		if err := s.MigrateSet(ctx, earlier); err != nil {
			t.Fatalf("migrate with the set without the role migrations: %v", err)
		}
		before := recordedVersions(t, s)
		if len(before) == 0 || slices.ContainsFunc(before, func(v int) bool { return !withoutRole(v) }) {
			t.Fatalf("the set without the role migrations records %v, want some versions and none of %v", before, roleVersions)
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatalf("upgrade to the shipped set: %v", err)
		}
		upgraded := append(slices.Clone(before), roleVersions...)
		wantRecorded(t, s, upgraded)
		wantRoleSchema(t, s)
		if err := s.MigrateSet(ctx, earlier); err != nil {
			t.Fatalf("roll back: the set without the role migrations on the upgraded database: %v", err)
		}
		wantRecorded(t, s, upgraded)
		check, err := s.CheckSetVersions(ctx, earlier)
		if err != nil {
			t.Fatalf("check the upgraded database against the set without the role migrations: %v", err)
		}
		noFile := slices.Sorted(slices.Values(check.NoFile))
		if len(check.Refusals) != 0 || !slices.Equal(noFile, roleVersions) {
			t.Fatalf("after the rollback: refusals %v, versions with no file %v; want none and %v", check.Refusals, noFile, roleVersions)
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatalf("upgrade again after the rollback: %v", err)
		}
		wantRecorded(t, s, upgraded)
		shipped, err := s.CheckVersions(ctx)
		if err != nil {
			t.Fatalf("check the database against the shipped set: %v", err)
		}
		if !shipped.OK() {
			t.Fatalf("the shipped set's check is not OK: refusals %v, versions with no file %v", shipped.Refusals, shipped.NoFile)
		}
	})
	// The other changes' versions this tree does not ship: once one merges, its own file takes the
	// version, and a database applies it as any shipped migration.
	unshipped := unshippedVersions(t, othersVersions)
	others := numberedSet(unshipped...)
	all := func(int) bool { return true }
	for _, order := range []struct {
		name               string
		first              MigrationSet
		holds, arrivesLate []int
	}{
		{"other changes' versions after the role migrations", MigrationSet{Files: shippedSet(t, all), Table: versionTable, Earlier: earlierTexts}, roleVersions, unshipped},
		{"other changes' versions before the role migrations", MigrationSet{Files: withFiles(earlierFiles, others), Table: versionTable, Earlier: earlierTexts}, unshipped, roleVersions},
	} {
		t.Run(order.name, func(t *testing.T) {
			if len(unshipped) == 0 {
				t.Skipf("the shipped set holds each of versions %v, so none of them can arrive later", othersVersions)
			}
			s := emptySchemaStore(t)
			if err := s.MigrateSet(ctx, order.first); err != nil {
				t.Fatalf("migrate with the first set: %v", err)
			}
			first := recordedVersions(t, s)
			for _, version := range order.holds {
				if !slices.Contains(first, version) {
					t.Fatalf("the first set records %v, want version %d", first, version)
				}
			}
			for _, version := range order.arrivesLate {
				if slices.Contains(first, version) {
					t.Fatalf("the first set records %v, want no version %d before the second set", first, version)
				}
			}
			both := MigrationSet{Files: withFiles(shippedSet(t, all), others), Table: versionTable, Earlier: earlierTexts}
			if err := s.MigrateSet(ctx, both); err != nil {
				t.Fatalf("migrate with the shipped set and versions %v: %v", unshipped, err)
			}
			want := append(append(slices.Clone(first), unshipped...), roleVersions...)
			slices.Sort(want)
			want = slices.Compact(want)
			wantRecorded(t, s, want)
			wantRoleSchema(t, s)
			for _, version := range unshipped {
				if !hasTable(t, s, fmt.Sprintf("numbered_%d", version)) {
					t.Errorf("table numbered_%d does not exist", version)
				}
			}
		})
	}
}

// numberedSet is a set of one migration per version, each making the table numbered_<version>.
func numberedSet(versions ...int) fstest.MapFS {
	set := fstest.MapFS{}
	for _, version := range versions {
		set[fmt.Sprintf("migrations/%04d_numbered.up.sql", version)] = &fstest.MapFile{
			Data: fmt.Appendf(nil, "create table numbered_%d (id integer)", version),
		}
	}
	return set
}

// unshippedVersions is the versions of versions that no shipped migration has.
func unshippedVersions(t *testing.T, versions []int) []int {
	t.Helper()
	shipped := shippedSet(t, func(int) bool { return true })
	var unshipped []int
	for _, version := range versions {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(shipped)), func(name string) bool {
			return strings.HasPrefix(name, fmt.Sprintf("migrations/%04d_", version))
		}) {
			unshipped = append(unshipped, version)
		}
	}
	return unshipped
}

func withFiles(sets ...fstest.MapFS) fstest.MapFS {
	all := fstest.MapFS{}
	for _, set := range sets {
		maps.Copy(all, set)
	}
	return all
}

func wantShareRefusal(t *testing.T, s *Store, set fstest.MapFS, version int) {
	t.Helper()
	err := s.migrate(context.Background(), set)
	if err == nil {
		t.Fatalf("the runner applied a set with two files of version %d", version)
	}
	for _, want := range []string{"none applied", fmt.Sprintf("share version %d", version)} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the runner's refusal %q does not say %q", err, want)
		}
	}
}

func recordedVersions(t *testing.T, s *Store) []int {
	t.Helper()
	rows, err := s.Pool.Query(context.Background(), "select version from "+pgx.Identifier{versionTable}.Sanitize()+" order by version")
	if err != nil {
		t.Fatalf("read %s: %v", versionTable, err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read %s: %v", versionTable, err)
	}
	return versions
}

func wantRecorded(t *testing.T, s *Store, want []int) {
	t.Helper()
	want = slices.Sorted(slices.Values(want))
	if got := recordedVersions(t, s); !slices.Equal(got, want) {
		t.Fatalf("%s records %v, want %v", versionTable, got, want)
	}
}

func wantRoleSchema(t *testing.T, s *Store) {
	t.Helper()
	for _, table := range []string{"github_role_steps", "github_role_step_ends"} {
		if !hasTable(t, s, table) {
			t.Errorf("table %s does not exist", table)
		}
	}
	for _, column := range [][2]string{{"enrollments", "launch_generation"}, {"requests", "github_role_step"}} {
		var exists bool
		if err := s.Pool.QueryRow(context.Background(), `select exists (select 1 from information_schema.columns
			where table_schema = current_schema() and table_name = $1 and column_name = $2)`, column[0], column[1]).Scan(&exists); err != nil {
			t.Fatalf("read column %s.%s: %v", column[0], column[1], err)
		}
		if !exists {
			t.Errorf("column %s.%s does not exist", column[0], column[1])
		}
	}
}

func hasTable(t *testing.T, s *Store, name string) bool {
	t.Helper()
	var exists bool
	if err := s.Pool.QueryRow(context.Background(), "select to_regclass($1::text) is not null", name).Scan(&exists); err != nil {
		t.Fatalf("look up table %s: %v", name, err)
	}
	return exists
}
