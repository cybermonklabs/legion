package api

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// A policy keeps a condition out of an index unless its operator is leakproof. Each step of the
// changed_after walk must still start at the entry it left as the request role, or a page reads
// every entry of issue_last_event once for each issue it examines.
// If this test fails because it is brittle, delete it.
func TestTheChangedAfterWalksKeepTheirIndexesUnderRowSecurity(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "WALK", "OTHER")
	seedExec(t, database, "the issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select p.key || '-' || n, p.key, n, 'Issue ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from unnest(array['WALK', 'OTHER']) as p(key) cross join generate_series(1, 300) n`)
	seedExec(t, database, "an event of each issue", `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select key, last_seq + 1, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false
		from issues order by number, project_key`)
	seedExec(t, database, "the issues' newest seq", `update issues set last_seq = last_seq + 1`)
	seedExec(t, database, "the statistics", `analyze`)

	var horizon int64
	if err := database.Pool.QueryRow(t.Context(), `select max(last_event_id) from issue_last_event`).Scan(&horizon); err != nil {
		t.Fatalf("read the newest entry: %v", err)
	}
	viewer := access.VisibilityArgument(model.Viewer{All: true, Open: true})
	const cursor, limit = int64(0), 50
	for _, walk := range []struct {
		name, index string
		filters     v2IssueFilterSet
		projects    []string
	}{
		{"every project", "issue_last_event_last_event_id", v2IssueFilterSet{ChangedAfter: true}, []string{}},
		{"one project", "issue_last_event_project_last_event_id", v2IssueFilterSet{ChangedAfter: true, ProjectScan: true}, []string{"WALK"}},
	} {
		page := []any{
			walk.projects, []string{}, "", (*time.Time)(nil), []string{}, false, []int16{}, false,
			(*time.Time)(nil), (*time.Time)(nil), []string{}, false, false, false, false, "", "",
			(*time.Time)(nil), viewer, "", false, (*string)(nil), false, []string(nil), false,
			cursor, horizon, limit,
		}
		examined := v2IssueListRead{filters: walk.filters, projects: walk.projects, viewer: viewer}.examinedArguments(cursor, horizon)
		hiding := walk.filters
		hiding.HidesRows = true
		for _, read := range []struct {
			name      string
			key       v2IssueListTextKey
			arguments []any
		}{
			{"the page", v2IssueListTextKey{filters: walk.filters}, page},
			{"the page of a reader from whom rows are hidden", v2IssueListTextKey{filters: hiding}, page},
			{"the examined count", v2IssueListTextKey{filters: walk.filters, examined: true}, examined},
		} {
			t.Run(read.name+" of "+walk.name, func(t *testing.T) {
				statement, err := v2IssueListText(read.key)
				if err != nil {
					t.Fatal(err)
				}
				plan := planAsRequest(t, database, statement, read.arguments...)
				steps := 0
				for _, scan := range explaintest.ScanReads(t, plan) {
					if scan.Relation != lastEventTable {
						continue
					}
					steps++
					if scan.Node.Index != walk.index || !strings.Contains(scan.Node.IndexCond, "last_event_id") {
						t.Errorf("%s on `%s`, want %s from the entry that the walk left:\n%s", scan.Node, scan.Node.IndexCond, walk.index, plan)
					}
					if scan.Node.RowsRemovedByFilter > 0 {
						t.Errorf("%s dropped %.0f entries a step, want none:\n%s", scan.Node, scan.Node.RowsRemovedByFilter, plan)
					}
				}
				if steps != 2 {
					t.Errorf("the walk reads %s in %d places, want its first step and its next:\n%s", lastEventTable, steps, plan)
				}
			})
		}
	}
}
