package question

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
)

func TestATablesColumnsFollowTheOrderTheWordsNameThem(t *testing.T) {
	issues := []string{"key", "title", "status", "assignee", "priority"}
	asks := []string{"issue_key", "question", "state", "waiting_on_person"}
	for _, c := range []struct {
		words   string
		columns []string
		want    []string
	}{
		{"list the open issues of OPS with their priority, assignee and title", issues, []string{"key", "priority", "assignee", "title", "status"}},
		{"a table of the title, key and status of the open bugs", issues, []string{"title", "key", "status", "assignee", "priority"}},
		{"which issues are open", issues, issues},
		{"list all asks by state, each with the question", asks, asks},
		{"the open asks: who they wait on, the question and the issue", asks, []string{"waiting_on_person", "question", "issue_key", "state"}},
	} {
		if got := inNamedOrder(c.words, c.columns); !slices.Equal(got, c.want) {
			t.Errorf("%q gives the columns %v, want %v", c.words, got, c.want)
		}
	}
}

func TestTheTextUnderATableMayGiveWhatStandsOutFromTheServersCount(t *testing.T) {
	const written = "Of the 4 open issues of OPS, 1 is P1, and 2 have no assignee."
	rows := []map[string]any{
		{"key": "OPS-1", "title": "Quote commas", "status": "todo", "priority": 1.0, "assignee": "gus@example.com"},
		{"key": "OPS-2", "title": "Nightly backup", "status": "todo", "priority": 3.0, "assignee": nil},
		{"key": "OPS-3", "title": "Harbour light", "status": "in_progress", "priority": 3.0, "assignee": nil},
		{"key": "OPS-4", "title": "Second ferry", "status": "todo", "priority": 3.0, "assignee": "ana@example.com"},
	}
	listed, err := json.Marshal(map[string]any{"items": rows, "total": len(rows)})
	if err != nil {
		t.Fatal(err)
	}
	run := ferryRun(written, "The table shows the open issues of OPS.")
	run.reads["/api/v2/issues?limit=200&offset=0"] = string(listed)
	run.yes = map[string]bool{aspectRecords: true, aspectListing: true, aspectTable: true, pickItems: true}
	run.picks = map[string]string{pickShape: shapeTable, pickGroup: "none"}
	outcome := ask(t, run, "a table of the open issues of OPS with their priority and assignee")
	if len(run.drawn) != 1 || !slices.Equal(run.drawn[0].Columns, []string{"key", "priority", "assignee", "title", "status"}) {
		t.Fatalf("the table drawn is %+v, want the columns in the order the words name them", run.drawn)
	}
	counts := map[string]map[string]int{}
	for _, s := range spreadOf(rows, run.drawn[0].Columns) {
		counts[s.column] = s.counts
	}
	if !maps.Equal(counts["priority"], map[string]int{"P1": 1, "P3": 3}) || !maps.Equal(counts["assignee"], map[string]int{"": 2, "gus@example.com": 1, "ana@example.com": 1}) {
		t.Errorf("the server counted %v, want each priority and assignee of the four rows", counts)
	}
	if outcome.Answer != written || len(run.inputs) != 1 {
		t.Errorf("the answer is %q after %d drafts, want the first draft, whose numbers the server counted, kept", outcome.Answer, len(run.inputs))
	}
}

// TestATableThatTheWriterMakesOfTheServersCountsIsKept: a Markdown table whose numbers are the
// server's counts of the rows it drew is kept in the first draft.
func TestATableThatTheWriterMakesOfTheServersCountsIsKept(t *testing.T) {
	const written = "Of the 4 open issues of OPS, 1 is P1.\n\n| Priority | Open issues |\n| --- | --- |\n| P1 | 1 |\n| P3 | 3 |"
	rows := []map[string]any{
		{"key": "OPS-1", "title": "Quote commas", "status": "todo", "priority": 1.0, "assignee": "gus@example.com"},
		{"key": "OPS-2", "title": "Nightly backup", "status": "todo", "priority": 3.0, "assignee": nil},
		{"key": "OPS-3", "title": "Harbour light", "status": "in_progress", "priority": 3.0, "assignee": nil},
		{"key": "OPS-4", "title": "Second ferry", "status": "todo", "priority": 3.0, "assignee": "ana@example.com"},
	}
	listed, err := json.Marshal(map[string]any{"items": rows, "total": len(rows)})
	if err != nil {
		t.Fatal(err)
	}
	run := ferryRun(written, "The table shows the open issues of OPS.")
	run.reads["/api/v2/issues?limit=200&offset=0"] = string(listed)
	run.yes = map[string]bool{aspectRecords: true, aspectListing: true, aspectTable: true, pickItems: true}
	run.picks = map[string]string{pickShape: shapeTable, pickGroup: "none"}
	outcome := ask(t, run, "a table of the open issues of OPS with their priority and assignee")
	if outcome.Answer != written || len(run.inputs) != 1 {
		t.Errorf("the answer is %q after %d drafts, want the first draft, whose table gives the server's counts, kept", outcome.Answer, len(run.inputs))
	}
}
