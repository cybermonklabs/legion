package activity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAReadByIssueNamesNoViewOfTheExperimentSet holds the shared core to the activity view set:
// every store view it names belongs to that set, and no file of the package names a view of the
// experiment set, whose production reads wait on the store's access proof. The test first proves
// that it reads the package at all and finds the six views the cut reads, so a run that enumerated
// nothing fails instead of passing.
func TestAReadByIssueNamesNoViewOfTheExperimentSet(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read the package: %v", err)
	}
	sources := map[string]string{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".go" {
			continue
		}
		text, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		sources[name] = string(text)
	}
	if len(sources) < 2 {
		t.Fatalf("the package read %d Go files, so this check enumerated nothing", len(sources))
	}
	for _, view := range CutViewNames() {
		if !strings.HasPrefix(view, "events.activity_") || !strings.HasSuffix(view, "_public") {
			t.Errorf("the cut reads %q, which is no row view of the activity set", view)
		}
		found := false
		for _, text := range sources {
			if strings.Contains(text, view) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("no file of the package names %q, so this check cannot see the views the cut reads", view)
		}
	}
	for name, text := range sources {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, "experiment_session") || strings.Contains(line, "events.experiment_") {
				t.Errorf("%s names a view of the experiment set: %s", name, strings.TrimSpace(line))
			}
		}
	}
}
