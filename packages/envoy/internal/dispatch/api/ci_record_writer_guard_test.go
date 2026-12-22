//go:build !race

// The guard is static: it reads the repository's files, so the race detector adds nothing to it.

package api

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/cirecordwriters"
)

// TestNoMigrationOrScriptWritesTheCIRecord enforces, outside the module's Go code, that only
// Dispatch's CI intake writes its CI record: a repair or backfill answer reaches the record only as
// a message on the GitHub lane that the intake applies. The code-rule analyzer cirecordwriters
// holds the module's Go code to that. This test holds every other file of the envoy module that the
// text scan reads (moduleTextScanSkipped): migrations, seeds and scripts in SQL, shell, Python,
// TypeScript and JavaScript. None may write a table of cirecordwriters.Tables; the record's own
// migration creates them and writes no row. Its pattern and its skip rule are first held to what
// they must and must not count, so a pattern or a skip rule that missed a writer fails here.
func TestNoMigrationOrScriptWritesTheCIRecord(t *testing.T) {
	t.Parallel()
	for text, want := range map[string][]string{
		"UPDATE ci_check_runs SET read_at = now();":                    {"ci_check_runs"},
		"insert into public.ci_event_gaps (stream_epoch) values (1);":  {"ci_event_gaps"},
		"truncate table ci_event_positions, ci_event_projections;":     {"ci_event_positions", "ci_event_projections"},
		"copy ci_event_parked from stdin;":                             {"ci_event_parked"},
		"create table ci_event_held (delivery_id text not null);":      nil,
		"select * from ci_check_runs where check_run_id = 1;":          nil,
		"insert into ci_check_runs_archive (check_run_id) values (1);": nil,
	} {
		if got := cirecordwriters.WritesIn(sqlWhitespace.ReplaceAllString(strings.ToLower(text), " ")); !slices.Equal(got, want) {
			t.Errorf("the guard reads %q as writing %v, want %v", text, got, want)
		}
	}
	if !moduleTextScanSkipped("ci_event_intake_test.go", fakeFile("ci_event_intake_test.go")) ||
		moduleTextScanSkipped("20261222141718_ci_check_runs.up.sql", fakeFile("20261222141718_ci_check_runs.up.sql")) {
		t.Error("the text scan reads a test file, or leaves out a migration")
	}
	if t.Failed() {
		return
	}
	var offences []string
	scanned := readModuleText(t, func(path, text string) {
		if tables := cirecordwriters.WritesIn(text); len(tables) > 0 {
			offences = append(offences, path+" writes "+strings.Join(tables, ", "))
		}
	})
	if len(offences) > 0 {
		t.Fatalf("only Dispatch's CI intake writes its CI record, and these files write it too:\n\t%s\n"+
			"Publish the answer on the GitHub lane as a repair message (internal/dispatch/lanerepair) and let the "+
			"intake apply it: a write of its own would skip the order, the claims and the position the intake keeps.",
			strings.Join(offences, "\n\t"))
	}
	if scanned < 500 {
		t.Fatalf("the module scan read %d files, want the module: %s is not its root", scanned, moduleRoot)
	}
}
