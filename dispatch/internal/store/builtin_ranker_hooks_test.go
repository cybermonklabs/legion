//go:build testhooks

package store

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/internal/pgmigrate"
)

func TestEachBaselineChosenAloneRunsWithoutPgTextsearch(t *testing.T) {
	t.Parallel()
	migrations, err := EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	gone := pgmigrate.CoveredWithoutFile(migrations)
	var baselines []int
	for _, migration := range migrations {
		if migration.Baseline == nil || !createsTextsearch(migration) {
			continue
		}
		baselines = append(baselines, migration.Version)
		chosen := slices.Clone(baselines)
		for _, covered := range migration.Baseline.Covers {
			if !slices.Contains(gone, covered.Version) {
				chosen = append(chosen, covered.Version)
			}
		}
		t.Run(migration.Name, func(t *testing.T) {
			t.Parallel()
			store := openEmptyTestStore(t)
			requireServerWithoutTextsearch(t, store)
			runs := countBaselineRuns(store)
			applied, err := store.MigrateVersions(context.Background(), nil, chosen)
			if err != nil {
				t.Fatalf("run the baseline and the versions it covers on a server without pg_textsearch: %v", err)
			}
			if *runs != 1 || !slices.Contains(applied, migration.Version) {
				t.Errorf("the run applied %d versions and ran a baseline %d times; want %s among them, and one run", len(applied), *runs, migration.Name)
			}
		})
	}
	if len(baselines) == 0 {
		t.Fatal("no embedded baseline creates pg_textsearch, so this test shows nothing")
	}
}
