package main

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside/comparison"
)

func TestAColumnOnTheLeftOutListIsNotComparedAndTheReportNamesIt(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	shapes := map[string]comparison.Table{"related_checks": {Name: "related_checks", Key: []string{"id"}}}
	got := run.Rows(shapes,
		[]comparison.Change{{Table: "related_checks", Op: "INSERT", New: row("id", "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "keyword_ms", float64(3), "total_ms", float64(3), "query", "tour")}},
		[]comparison.Change{{Table: "related_checks", Op: "INSERT", New: row("id", "9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902", "keyword_ms", float64(8), "total_ms", float64(8), "query", "tour")}})
	if len(got) != 0 {
		t.Fatalf("got %+v, want no difference: the durations each server measured are left out", got)
	}
	other := run.Rows(shapes,
		[]comparison.Change{{Table: "related_checks", Op: "INSERT", New: row("id", "c3f1a2b4-5d6e-4f70-8a9b-0c1d2e3f4a5b", "keyword_ms", float64(3), "query", "tour")}},
		[]comparison.Change{{Table: "related_checks", Op: "INSERT", New: row("id", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", "keyword_ms", float64(3), "query", "tours")}})
	if len(other) != 1 || other[0].Where != "table related_checks column query" {
		t.Fatalf("got %+v, want the query, which the list does not leave out", other)
	}
	if summary := newReport(nil, nil, &runLog{Passed: run.Passed()}, scope{}).markdown(); !strings.Contains(summary, "table related_checks column keyword_ms, 2 times: POST /asks") ||
		strings.Contains(summary, "table doc_updates column update") {
		t.Fatalf("the report does not name the column that the run left out, and no other:\n%s", summary)
	}
}

// A statement that inserts the keys of a set in no order of its own numbers them by each side's random ids,
// so the report names the table whose order is held to nothing. Its rows are compared all the same.
func TestTheRowsOfATableTheServerFillsInNoOrderAreComparedWithoutIt(t *testing.T) {
	t.Parallel()
	for table, column := range map[string]string{"backlink_pending": "key", "backlink_marks": "target_id"} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			shapes := map[string]comparison.Table{table: {Name: table, Key: []string{"id"}, Serial: map[string]string{"id": table + ".id"}}}
			wrote := func(names ...string) []comparison.Change {
				var rows []comparison.Change
				for k, name := range names {
					rows = append(rows, comparison.Change{Table: table, Op: "INSERT", Xact: "700", New: row("id", k+1, column, name)})
				}
				return rows
			}
			both := wrote("issue:A-1", "issue:A-2")
			run := onePlainRequest()
			namedOnly(t, run.Rows(shapes, both, wrote("issue:A-2", "issue:A-1")))
			namedOnly(t, onePlainRequest().Rows(shapes, both, wrote("issue:A-2", "issue:A-9")), "table "+table+" column "+column)
			namedOnly(t, onePlainRequest().Rows(shapes, both, wrote("issue:A-2")), "table "+table)
			namedOnly(t, onePlainRequest().Rows(shapes, both, wrote("issue:A-2", "issue:A-1", "issue:A-1")), "table "+table)
			if summary := newReport(nil, []string{table}, &runLog{Passed: run.Passed()}, scope{}).markdown(); !strings.Contains(summary, "table "+table) {
				t.Errorf("the report does not name the table whose order is held to nothing:\n%s", summary)
			}
		})
	}
}
