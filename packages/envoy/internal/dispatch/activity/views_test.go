package activity

import (
	"context"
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
	directory := packageDirectory(t)
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatalf("read the package at %s: %v", directory, err)
	}
	sources := map[string]string{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".go" {
			continue
		}
		text, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		sources[name] = string(text)
	}
	if len(sources) < 2 {
		t.Fatalf("the check read %d Go files of %s, so it enumerated nothing", len(sources), directory)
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

func packageDirectory(t *testing.T) string {
	t.Helper()
	for _, candidate := range []string{".", filepath.Join("packages", "envoy", "internal", "dispatch", "activity")} {
		if _, err := os.Stat(filepath.Join(candidate, "cut.go")); err == nil {
			return candidate
		}
	}
	t.Fatalf("the package's own Go files are not where this test runs, so it can see nothing")
	return ""
}

// TestTheExperimentReaderIsRegisteredOnlyWhenTheSettingTurnsItOn holds the table to the rule of
// the deployment: with the setting off, no key of by=experiment is in it, so the route answers
// 404 and reads nothing; with the setting on and a reader given, that one key is in it and the
// readers by issue are untouched.
func TestTheExperimentReaderIsRegisteredOnlyWhenTheSettingTurnsItOn(t *testing.T) {
	t.Parallel()
	stuck := IssueReader(func(context.Context, Read) (Page[IssueRow], error) { return Page[IssueRow]{}, nil })
	experiment := IssueReader(func(context.Context, Read) (Page[IssueRow], error) { return Page[IssueRow]{}, nil })
	byIssue := Key{By: ByIssue, State: StateStuck}
	byExperiment := Key{By: ByExperiment}
	for _, c := range []struct {
		name       string
		on         bool
		reader     IssueReader
		registered bool
	}{
		{"the setting off", false, experiment, false},
		{"the setting off and no reader", false, nil, false},
		{"the setting on and no reader", true, nil, false},
		{"the setting on with its reader", true, experiment, true},
	} {
		table := ReaderTable{byIssue: stuck}.WithExperiment(c.on, c.reader)
		if _, ok := table[byExperiment]; ok != c.registered {
			t.Errorf("%s: by=experiment registered = %v, want %v", c.name, ok, c.registered)
		}
		if _, ok := table[byIssue]; !ok {
			t.Errorf("%s: the reader by issue left the table", c.name)
		}
	}
}
