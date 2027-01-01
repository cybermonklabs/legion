package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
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
				if path != "" {
					built["migrations/"+entry.Name()] = &fstest.MapFile{Data: read(path)}
				}
			}
			migrations, err := pgmigrate.LoadBuilt(built, "migrations")
			if err != nil {
				t.Fatalf("a server of this build refuses to start: %v", err)
			}
			plan := pgmigrate.PlanRun(migrations, nil, func(int) bool { return true })
			for _, change := range build.changes {
				if filepath.Dir(change.source) != migrationsDirectory {
					continue
				}
				name := filepath.Base(change.source)
				if !slices.ContainsFunc(plan.Steps, func(m pgmigrate.Migration) bool { return m.Name == name }) {
					t.Errorf("an empty database takes %s from the baseline %s, not from the file this build changes", name, plan.Baseline.Name)
				}
			}
		})
	}
}
