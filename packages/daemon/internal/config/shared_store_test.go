package config

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

func TestOverlaySharedStoreUsesKeyPresence(t *testing.T) {
	for _, tc := range []struct {
		name, body     string
		shared, failed bool
	}{
		{"memory nested", "memory:\n  backend: null\n", true, false},
		{"memory dotted", "memory.backend: false\n", true, false},
		{"hindsight nested", "hindsight:\n  apiUrl: ''\n", true, false},
		{"hindsight dotted", "hindsight.apiUrl: null\n", true, false},
		{"storage nested", "session:\n  storage: file\n", true, false},
		{"storage dotted", "session.storage: file\n", true, false},
		{"dsn nested", "session:\n  sql:\n    dsnFile: /secret\n", true, false},
		{"dsn dotted", "session.sql.dsnFile: null\n", true, false},
		{"dsn mixed", "session:\n  sql.dsnFile: ''\n", true, false},
		{"merged mapping", "defaults: &d {backend: local}\nmemory:\n  <<: *d\n", true, false},
		{"mixed key types", "session:\n  1: ignored\n  sql:\n    dsnFile: null\n", true, false},
		{"not text matching", "# memory.backend: on\nnote: session.sql.dsnFile\nother:\n  memory.backend: on\nmemory:\n  backendExtra: on\n", false, false},
		{"empty", "", false, false},
		{"malformed", "memory: [", false, true},
		{"duplicate", "memory.backend: a\nmemory.backend: b\n", false, true},
		{"multiple documents", "other: a\n---\nmemory.backend: on\n", false, true},
		{"not mapping", "- memory.backend\n", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "overlay.yml")
			if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := OverlaySharedStore(path)
			if (err != nil) != tc.failed || got != tc.shared {
				t.Fatalf("OverlaySharedStore = %v, %v, want %v, error %v", got, err, tc.shared, tc.failed)
			}
		})
	}
	if _, err := OverlaySharedStore(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing overlay classified as safe")
	}
}

func TestExperimentClassificationSnapshotsIncludeMemoryAndUnknown(t *testing.T) {
	cfg := Config{Project: "TEST", Projects: map[string]Project{"TEST": {
		Memory: Memory{ConfigFiles: []string{"/memory"}},
		Experiments: []Experiment{{Name: "other", Variants: []Variant{
			{Name: "shared", ConfigFiles: []string{"/shared", "/safe"}},
			{Name: "safe", ConfigFiles: []string{"/safe"}},
			{Name: "unknown", ConfigFiles: []string{"/safe", "/unknown"}},
			{Name: "instructions", InstructionsPath: "/instructions.md"},
		}}},
	}}}
	cfg.InitExperimentPolicy()
	copy := cfg
	before := cfg.ExperimentsDeclared()
	report := map[string]bool{"/memory": true, "/shared": true, "/safe": false}
	copy.RecordOverlaySharedStore(report)
	report["/memory"] = false
	after := cfg.ExperimentsDeclared()
	if before[0].Variants[0].SharedStore != SharedStoreUnknown || after[0].Variants[0].SharedStore != SharedStorePresent {
		t.Fatalf("memory snapshots changed or report not shared: before %+v, after %+v", before, after)
	}
	want := []SharedStoreState{SharedStorePresent, SharedStoreSafe, SharedStoreUnknown, SharedStoreSafe}
	private := PrivateExperiments(after)
	for i, variant := range after[1].Variants {
		if variant.SharedStore != want[i] || private[1].Variants[i].Excluded() != (i == 0 || i == 2) || variant.Excluded() {
			t.Errorf("variant %s classification %+v, private %+v", variant.Name, variant, private[1].Variants[i])
		}
	}
	copy.RecordOverlaySharedStore(nil)
	if got := cfg.ExperimentsDeclared()[0].Variants[0].SharedStore; got != SharedStorePresent {
		t.Fatalf("empty private report erased public classification: %v", got)
	}
	if cfg.Projects["TEST"].Experiments[0].Variants[0].SharedStore != SharedStoreUnknown {
		t.Fatal("a classification mutated the loaded project declaration")
	}
}

func TestExperimentClassificationUpdatesDoNotMutateReaders(t *testing.T) {
	cfg := Config{Project: "TEST", Projects: map[string]Project{"TEST": {Memory: Memory{ConfigFiles: []string{"/memory"}}}}}
	cfg.InitExperimentPolicy()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 100 {
				cfg.RecordOverlaySharedStore(map[string]bool{"/memory": true})
				_ = PrivateExperiments(cfg.ExperimentsDeclared())
			}
		})
	}
	wg.Wait()
}

func TestOverlaySharedStoreBatchKeepsFailedFilesUnknown(t *testing.T) {
	dir := t.TempDir()
	safe, shared, invalid := filepath.Join(dir, "safe.yml"), filepath.Join(dir, "shared.yml"), filepath.Join(dir, "invalid.yml")
	for file, body := range map[string]string{
		safe:    "retry.modelFallback: false\n",
		shared:  "session.storage: sql\n",
		invalid: "not a mapping\n",
	} {
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	missing := filepath.Join(dir, "missing.yml")
	got := ClassifyOverlayFiles(slices.Values([]string{safe, shared, safe, invalid, missing, invalid, missing}))
	if want := map[string]bool{safe: false, shared: true}; !maps.Equal(got, want) {
		t.Fatalf("batch classifications = %v, want %v with failed files absent", got, want)
	}
}
