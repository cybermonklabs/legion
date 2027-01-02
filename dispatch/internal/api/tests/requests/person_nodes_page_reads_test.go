//go:build testhooks

package requests_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/graph"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/explaintest"
)

// TestAPageOfThePersonNodesVisitsItsOwnHoursAlone holds a page of a person's list to the entries of
// the hours it lies in, wherever in the list it is and however long the list is, for a reader from
// whom nothing is hidden: the bounds are the same for a list of four days and for one of forty. Its
// total reads each hour once, and then it reads the hours of its own days, two at most. A bitmap scan
// counts a row in the index and in the table. The steps from one project of the person to the next
// read two hours more at most, here and in the question whether there is a page. It reads no tie and
// no node of a kind that the list never shows, so the ties that a session repeats and the asks that
// the person wrote cost it nothing.
func TestAPageOfThePersonNodesVisitsItsOwnHoursAlone(t *testing.T) {
	t.Parallel()
	const anHour, limit, sessions, repeats, asks = 3, 20, 60, 40, 100
	const insertTie = `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) `
	hours := map[string]int{"short": 4 * 24, "long": 40 * 24}
	recorder := &storetest.StatementArgsRecorder{}
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: recorder})
	issue := apitest.CreateInteractionIssue(t, handler, "OPEN", "The issue of every comment", "# Spec\n\nA passage.\n").Key
	apitest.SeedExec(t, database, "the reader", `
		insert into people (email, member_kind) values ('carol', 'full') on conflict (email) do update set member_kind = excluded.member_kind`)
	for login, count := range hours {
		apitest.SeedExec(t, database, "the person "+login, `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('person', $1, 'person', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0)`, login)
		apitest.SeedExec(t, database, "the comments that reached "+login, `
			insert into comments (id, issue_key, author, body, created_at)
			select md5($2 || '-' || n)::uuid, $1, '{"kind":"user","id":"alice"}', 'Remark ' || n, timestamptz '2026-11-01T00:10:00Z' + (n - 1) / $4::int * interval '1 hour'
			from generate_series(1, $3::int * $4::int) n`, issue, login, count, anHour)
		apitest.SeedExec(t, database, "their deliveries", insertTie+`
			select 'comment', md5($1 || '-' || n)::uuid::text, 'delivered_to', 'session', $1 || '-' || n % $3::int, now(), '{"kind":"user","id":"alice"}', 0, true
			from generate_series(1, $2::int) n`, login, count*anHour, sessions)
		apitest.SeedExec(t, database, "asks, which no list shows, by "+login, insertTie+`
			select 'ask', 'of-' || $1 || '-' || n, 'authored_by', 'person', $1, now(), '{"kind":"user","id":"alice"}', 0, true
			from generate_series(1, $2::int) n`, login, asks)
	}
	tieEachSession := func(times int) {
		t.Helper()
		apitest.SeedExec(t, database, "the ties of the sessions to their persons", insertTie+`
			select 'session', login || '-' || n, 'alias_of', 'person', login, now(), '{"kind":"user","id":"alice"}', 0, true
			from unnest(array['short', 'long']) login, generate_series(0, $1::int - 1) n, generate_series(1, $2::int)`, sessions, times)
		for _, table := range []string{"person_nodes", "person_node_hours", "comments", "graph_nodes", "graph_tuples"} {
			apitest.VacuumUntilAllVisible(t, database, table)
		}
	}
	rowsRead := func(statements ...storetest.RecordedStatement) (map[string]float64, string) {
		t.Helper()
		read, outlines := map[string]float64{}, []string{}
		for _, statement := range statements {
			plan := explaintest.AnalyzedPlanUnder(t, t.Context(), database.Pool, statement.SQL, []string{"set local enable_seqscan = off"}, statement.Args...)
			for _, scan := range explaintest.ScanReads(t, plan) {
				read[scan.Relation] += scan.RowsRead
			}
			outlines = append(outlines, explaintest.Outline(t, plan))
		}
		return read, strings.Join(outlines, "\n")
	}
	requireItsOwnHours := func(when string) {
		t.Helper()
		for login, count := range hours {
			total := count * anHour
			for _, offset := range []int{0, total / 2, total - limit} {
				before := len(recorder.Matching())
				listed := apitest.DispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v1/people/%s/nodes?limit=%d&offset=%d", login, limit, offset), nil, "carol")
				page := apitest.DecodeBody[graph.PersonNodesForTest](t, listed)
				if listed.Code != http.StatusOK || page.Total != total || len(page.Rows) != limit {
					t.Fatalf("the list of %s from %d: status=%d total=%d rows=%d, want %d and %d", login, offset, listed.Code, page.Total, len(page.Rows), total, limit)
				}
				ofTheList := slices.DeleteFunc(slices.Clone(recorder.Matching()[before:]), func(statement storetest.RecordedStatement) bool {
					return !strings.Contains(statement.SQL, "person_node_hours") && !strings.Contains(statement.SQL, graphstore.TupleAuthoredBy)
				})
				if len(ofTheList) != 2 {
					t.Fatalf("the read of %s's page ran %d statements over what a person wrote, want 2", login, len(ofTheList))
				}
				read, plans := rowsRead(ofTheList...)
				for table, most := range map[string]float64{
					"person_nodes":      limit + 2*anHour + 1,
					"person_node_hours": 2*float64(count+2*24) + 4,
					"comments":          2 * limit,
					"graph_tuples":      0,
				} {
					if read[table] > most {
						t.Errorf("%s, a page of %s's %d entries from %d visits %.0f rows of %s, want at most %.0f:\n%s", when, login, total, offset, read[table], table, most, plans)
					}
				}
				if read["person_nodes"] < limit {
					t.Errorf("%s, a page of %s's list visits %.0f rows of person_nodes, want its %d at least, so the count does not see what the page reads:\n%s", when, login, read["person_nodes"], limit, plans)
				}
			}
		}
	}
	tieEachSession(1)
	requireItsOwnHours("with one tie for each session")
	tieEachSession(repeats - 1)
	requireItsOwnHours("with forty ties for each session")

	read, plans := rowsRead(storetest.RecordedStatement{
		SQL: `select count(*) from graph_tuples where to_kind = 'person' and to_id = 'long' and kind = 'alias_of'`,
	})
	if read["graph_tuples"] == 0 {
		t.Errorf("a read of the ties themselves counts none, so the count would not notice a page that reads them:\n%s", plans)
	}
}
