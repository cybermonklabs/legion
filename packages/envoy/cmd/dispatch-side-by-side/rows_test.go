package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

func TestAColumnOnTheLeftOutListIsNotComparedAndTheReportNamesIt(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	shapes := map[string]sidebyside.ComparisonTable{"related_checks": {Name: "related_checks", Key: []string{"id"}}}
	got := run.Rows(0, shapes,
		[]sidebyside.ComparisonChange{{Table: "related_checks", Op: "INSERT", New: row("id", "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "keyword_ms", float64(3), "total_ms", float64(3), "query", "tour")}},
		[]sidebyside.ComparisonChange{{Table: "related_checks", Op: "INSERT", New: row("id", "9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902", "keyword_ms", float64(8), "total_ms", float64(8), "query", "tour")}})
	if len(got) != 0 {
		t.Fatalf("got %+v, want no difference: the durations each server measured are left out", got)
	}
	other := run.Rows(0, shapes,
		[]sidebyside.ComparisonChange{{Table: "related_checks", Op: "INSERT", New: row("id", "c3f1a2b4-5d6e-4f70-8a9b-0c1d2e3f4a5b", "keyword_ms", float64(3), "query", "tour")}},
		[]sidebyside.ComparisonChange{{Table: "related_checks", Op: "INSERT", New: row("id", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", "keyword_ms", float64(3), "query", "tours")}})
	if len(other) != 1 || other[0].Where != "table related_checks column query" {
		t.Fatalf("got %+v, want the query, which the list does not leave out", other)
	}
	var named []string
	for _, item := range newReport(nil, nil, &runLog{}, scope{}).LeftOut {
		named = append(named, item.What)
	}
	if !slices.Contains(named, "column related_checks.keyword_ms") || !slices.Contains(named, "column doc_updates.update") {
		t.Fatalf("the report leaves out %v, want each column of the list named", named)
	}
}

// A statement that inserts the keys of a set in no order of its own numbers them by each side's random ids,
// so the report names the table whose order is held to nothing. Its rows are compared all the same.
func TestTheRowsOfATableTheServerFillsInNoOrderAreComparedWithoutIt(t *testing.T) {
	t.Parallel()
	for table, column := range map[string]string{"backlink_pending": "key", "backlink_marks": "target_id"} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			shapes := map[string]sidebyside.ComparisonTable{table: {Name: table, Key: []string{"id"}, Serial: map[string]string{"id": table + ".id"}}}
			wrote := func(names ...string) []sidebyside.ComparisonChange {
				var rows []sidebyside.ComparisonChange
				for k, name := range names {
					rows = append(rows, sidebyside.ComparisonChange{Table: table, Op: "INSERT", Xact: "700", New: row("id", k+1, column, name)})
				}
				return rows
			}
			both := wrote("issue:A-1", "issue:A-2")
			namedOnly(t, onePlainRequest().Rows(0, shapes, both, wrote("issue:A-2", "issue:A-1")))
			namedOnly(t, onePlainRequest().Rows(0, shapes, both, wrote("issue:A-2", "issue:A-9")), "table "+table+" column "+column)
			namedOnly(t, onePlainRequest().Rows(0, shapes, both, wrote("issue:A-2")), "table "+table)
			namedOnly(t, onePlainRequest().Rows(0, shapes, both, wrote("issue:A-2", "issue:A-1", "issue:A-1")), "table "+table)
			if summary := newReport(nil, []string{table}, newRunLog(nil), scope{}).markdown(); !strings.Contains(summary, "- the order of the rows of table "+table+": ") {
				t.Errorf("the report does not name the table whose order is held to nothing:\n%s", summary)
			}
		})
	}
}
