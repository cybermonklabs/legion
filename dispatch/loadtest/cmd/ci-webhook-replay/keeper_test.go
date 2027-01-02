package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestKeeperDetectsMissingNotificationCoverage(t *testing.T) {
	t.Parallel()
	want := []string{"notifications.github.>", "notifications.dispatch.>"}
	for _, row := range []struct {
		name    string
		filters []string
		missing []string
	}{
		{"one filter per lane", want, nil},
		{"deeper wildcard misses other GitHub topics", []string{"notifications.github.*.*.ci.>", "notifications.dispatch.>"}, want[:1]},
		{"no filter", nil, want},
		{"every notification", []string{"notifications.>"}, nil},
	} {
		if got := keeperMissingSubjects(row.filters, want); !slices.Equal(got, row.missing) {
			t.Errorf("%s: missing %q, want %q", row.name, got, row.missing)
		}
	}
}

func TestAKeepersFiltersAreReadFromBothFields(t *testing.T) {
	t.Parallel()
	filters, err := keeperFilters([]byte(`{"config":{"filter_subject":"","filter_subjects":["notifications.dispatch.>","*.github.>"]}}`))
	if err != nil || !slices.Equal(filters, []string{"notifications.dispatch.>", "*.github.>"}) {
		t.Fatalf("keeperFilters = %q, %v; want both filter_subjects and no empty filter", filters, err)
	}
}

func TestTheListenersKeeperRetainsEveryNotificationSubject(t *testing.T) {
	t.Parallel()
	filters := envoybustest.RetentionDurableConfig().FilterSubjects
	if missing := keeperMissingSubjects(filters, testnatsstream.Subjects()); len(missing) != 0 {
		t.Fatalf("the listener's keeper misses %q", missing)
	}
}

func TestTheKeeperCommandTellsMissingCoverageFromUnknown(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	var printed strings.Builder
	for _, row := range []struct {
		name, path string
		code       int
	}{
		{"a keeper of non-CI filters", file("clean.json", `{"config":{"filter_subjects":["notifications.github.*.*.pr.>","notifications.dispatch.>"]}}`), 1},
		{"a keeper with *.github.>", file("wild.json", `{"config":{"filter_subjects":["notifications.dispatch.>","*.github.>"]}}`), 1},
		{"a keeper with >", file("all.json", `{"config":{"filter_subject":">"}}`), 0},
		{"a keeper with an explicit CI filter", file("ci.json", `{"config":{"filter_subjects":["notifications.github.*.*.ci.>"]}}`), 1},
		{"a keeper with no filter", file("none.json", `{"config":{"filter_subject":""}}`), 2},
		{"info that does not decode", file("bad.json", `not json`), 2},
		{"no info file", filepath.Join(dir, "missing.json"), 2},
	} {
		err := keeper([]string{"-consumer", row.path}, &printed)
		if got := exitCode(err); got != row.code {
			t.Errorf("%s: keeper exits %d (%v), want %d", row.name, got, err, row.code)
		}
		if unknown := errors.Is(err, errKeeperUnknown); unknown != (row.code == 2) {
			t.Errorf("%s: errors.Is(err, errKeeperUnknown) = %t (%v), want %t", row.name, unknown, err, row.code == 2)
		}
		if line := printed.String(); (line != "") != (row.code == 0) {
			t.Errorf("%s: the keeper printed %q, want a line only where it passes", row.name, line)
		}
		printed.Reset()
	}
}
