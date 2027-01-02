package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestEachWrongBuildRunsTheMigrationItChangesOnAnEmptyDatabase(t *testing.T) {
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "wrong-builds")
	if err := writeMutants(root, output); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(root, "packages/envoy", migrationsDirectory)
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string][]byte{}
	read := func(path string) []byte {
		if texts[path] == nil {
			text, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			texts[path] = text
		}
		return texts[path]
	}
	for _, build := range wrongBuilds {
		t.Run(build.name, func(t *testing.T) {
			var overlay struct{ Replace map[string]string }
			if err := json.Unmarshal(read(filepath.Join(output, build.name, "overlay.json")), &overlay); err != nil {
				t.Fatal(err)
			}
			built := fstest.MapFS{}
			for _, entry := range entries {
				path := filepath.Join(directory, entry.Name())
				if backing, replaced := overlay.Replace[path]; replaced {
					path = backing
				}
				built["migrations/"+entry.Name()] = &fstest.MapFile{Data: read(path)}
			}
			migrations, err := pgmigrate.LoadBuilt(built, "migrations")
			if err != nil {
				t.Fatalf("a server of this build refuses to start: %v", err)
			}
			plan := pgmigrate.PlanRun(migrations, nil, func(int) bool { return true })
			if plan.Baseline == nil {
				t.Fatal("an empty database starts from no baseline")
			}
			function := plan.Baseline.Name
			for _, step := range plan.Steps {
				if makesCountsFunction.MatchString(step.SQL) {
					function = step.Name
				}
			}
			for source, name := range map[string]string{baselineSource: plan.Baseline.Name, functionSource: function} {
				if !slices.ContainsFunc(build.changes, func(c change) bool { return c.source == source }) {
					continue
				}
				if _, changed := overlay.Replace[filepath.Join(directory, name)]; !changed {
					t.Errorf("an empty database takes %s from %s, which this build does not change", source, name)
				}
			}
		})
	}
}
