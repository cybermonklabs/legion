//go:build testhooks

package store

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cybermonklabs/legion/internal/pgmigrate"
	"github.com/cybermonklabs/legion/internal/testkit/testpg/testdb"
)

const (
	coveredTable    = 20261221100611
	coveredBuild    = 20261221100612
	coveredLater    = 20261221100613
	coveredBaseline = 20261221100614
)

const coveredTableText = "create table a (login text not null, replied_at timestamptz not null);\n"

// coveredSet answers a set whose baseline covers a table and a marked build of an index of it, and
// an ordinary file the baseline does not cover, as files and as the loaded set.
func coveredSet(t *testing.T) (fstest.MapFS, []pgmigrate.Migration) {
	t.Helper()
	files := fstest.MapFS{
		"migrations/20261221100611_a.up.sql": {Data: []byte(coveredTableText)},
		"migrations/20261221100612_a_index.up.sql": {Data: []byte("-- pgmigrate:non-transactional\n" +
			"create index concurrently if not exists a_index on a (login, replied_at desc);\n")},
		"migrations/20261221100613_b.up.sql": {Data: []byte("create table b (id integer primary key);\n")},
	}
	ordinary, err := pgmigrate.Load(files, "migrations")
	if err != nil {
		t.Fatalf("load the crafted ordinary files: %v", err)
	}
	var covers []pgmigrate.Covered
	for _, m := range ordinary {
		if m.Version == coveredTable || m.Version == coveredBuild {
			covers = append(covers, pgmigrate.CoveredRecord(m))
		}
	}
	body := coveredTableText + "create index a_index on a (login, replied_at desc);\n"
	files["migrations/20261221100614_baseline.up.sql"] = &fstest.MapFile{Data: []byte(baselineText(covers, body))}
	set, err := pgmigrate.Load(files, "migrations")
	if err != nil {
		t.Fatalf("load the crafted set: %v", err)
	}
	return files, set
}

// A baseline that covers a marked build leaves that build as the database holds it. On an empty
// database the baseline creates the index in its own transaction, so the run neither declares nor
// owes it, though the run holds every marked build back. On a database that recorded the build's
// version with the build owed, the run records the baseline, and the build stays declared and owed
// from the same owed_since. A set that no longer holds the build's file refuses that database
// unchanged. Once the index is built, a run of that set deletes the declaration, so a later drop of
// the index refuses no run.
func TestABaselineKeepsTheOwedStateOfAMarkedBuildItCovers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files, set := coveredSet(t)
	held := func(store *Store) *Store {
		store.largeTableBytes = -1
		store.migrations = set
		return store
	}
	t.Run("an empty database", func(t *testing.T) {
		t.Parallel()
		store := held(openEmptyTestStore(t))
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("migrate the set from empty: %v", err)
		}
		if got, want := recordedVersions(t, store), []int{coveredTable, coveredBuild, coveredLater, coveredBaseline}; !slices.Equal(got, want) {
			t.Errorf("schema_migrations records %v, want %v", got, want)
		}
		if _, valid, found := indexValidity(t, store, "a_index"); !found || !valid {
			t.Errorf("a_index found %t, valid %t after the baseline; want it valid", found, valid)
		}
		if owed := owedNames(t, store); len(owed) != 0 {
			t.Errorf("the run owes %v; want none, since the baseline built a_index", owed)
		}
		if declared := declaredNames(t, store); len(declared) != 0 {
			t.Errorf("the run declared %v; want none, since the baseline built a_index", declared)
		}
	})
	t.Run("a database that owes the build", func(t *testing.T) {
		t.Parallel()
		admin := adminDatabaseURL(t)
		url := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
		earlier := held(openStoreAt(t, url))
		if err := earlier.migrateThrough(ctx, pgmigrate.WithoutBaselines(files, "migrations"), coveredLater); err != nil {
			t.Fatalf("migrate the files without the baseline: %v", err)
		}
		want := []string{"public.a_index"}
		if owed := owedNames(t, earlier); !slices.Equal(owed, want) {
			t.Fatalf("before the baseline the database owes %v, want %v", owed, want)
		}
		declared, err := earlier.DeclaredIndexes(ctx)
		if err != nil || len(declared) != 1 {
			t.Fatalf("before the baseline the declared builds are %v, %v; want a_index alone", declared, err)
		}
		gone := maps.Clone(files)
		delete(gone, "migrations/20261221100611_a.up.sql")
		delete(gone, "migrations/20261221100612_a_index.up.sql")
		recorded := recordedVersions(t, earlier)
		if err := held(openStoreAt(t, url)).migrate(ctx, gone); err == nil || !strings.Contains(err.Error(), "public.a_index") || !strings.Contains(err.Error(), ReleasesWithCoveredFiles) {
			t.Fatalf("migrate a set without the owed build's file = %v, want a refusal that names public.a_index and %s", err, ReleasesWithCoveredFiles)
		}
		if got := recordedVersions(t, earlier); !slices.Equal(got, recorded) {
			t.Fatalf("the refused run changed schema_migrations from %v to %v", recorded, got)
		}
		store := held(openStoreAt(t, url))
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("migrate the whole set: %v", err)
		}
		if !slices.Contains(recordedVersions(t, store), coveredBaseline) {
			t.Errorf("the run did not record the baseline %d, which covers only recorded versions", coveredBaseline)
		}
		if _, _, found := indexValidity(t, store, "a_index"); found {
			t.Error("the record of the baseline built a_index; want the job to build it")
		}
		if owed := owedNames(t, store); !slices.Equal(owed, want) {
			t.Errorf("after the baseline the database owes %v, want %v", owed, want)
		}
		after, err := store.DeclaredIndexes(ctx)
		if err != nil || len(after) != 1 || after[0].Name() != declared[0].Name() || !after[0].OwedSince.Equal(declared[0].OwedSince) {
			t.Errorf("after the baseline the declared builds are %v, %v; want %v unchanged", after, err, declared)
		}
		for _, change := range []string{"create index a_index on a (login, replied_at desc)", "drop index a_index"} {
			if _, err := store.Pool.Exec(ctx, change); err != nil {
				t.Fatalf("%s: %v", change, err)
			}
			if err := held(openStoreAt(t, url)).migrate(ctx, gone); err != nil {
				t.Fatalf("migrate a set without the build's file after %q: %v", change, err)
			}
		}
	})
}
