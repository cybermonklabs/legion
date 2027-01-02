//go:build testhooks

package routes_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/explaintest"
)

// The read reaches each pair of an issue and an outside session through the index of session
// writes by issue, and reads that pair's writes alone: no write of the session on another issue,
// no event of Legion's daemon and no person's event.
func TestIssueTimelineOutsideWritesPlan(t *testing.T) {
	t.Parallel()
	const (
		sessions         = 12
		writesPerPair    = 5
		noisePerSession  = 40
		unrelatedIssues  = 20
		daemonAndPersons = 200
		wantRows         = sessions * 2 * writesPerPair
		marker           = "/* timeline outside writes */"
		index            = "events_issue_session_times"
	)
	recorder := &storetest.StatementArgsRecorder{}
	tour := testserver.NewRouteTourTracing(t, recorder)
	parent := tour.Issue(t)
	project := tour.ProjectOf(t, parent)
	apitest.SeedExec(t, tour.Database, "seed a started child and unrelated issues", `
		insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
		select $1 || '-' || (1000 + n), $1, 1000 + n, 'Fixture issue ' || n, 'in_progress',
		       case when n = 1 then $2 end, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(1, 1 + $3::int) n`, project, parent.Key, unrelatedIssues)
	child := project + "-1001"
	apitest.SeedExec(t, tour.Database, "seed outside sessions' writes, their writes elsewhere and other actors' events", `
		with sessions as (
			select n, case when n % 2 = 0 then gen_random_uuid()::text else 'named-session-' || n end as id from generate_series(1, $4::int) n
		), rows as (
			select issue, s.id as actor_id, 'session' as kind, w as at
			from sessions s cross join (values ($2), ($3)) pair(issue) cross join generate_series(1, $5::int) w
			union all
			select $1 || '-' || (1001 + 1 + (w % $7::int)), s.id, 'session', w
			from sessions s cross join generate_series(1, $6::int) w
			union all
			select case when w % 2 = 0 then $2 else $3 end, case when w % 4 < 2 then 'legion-daemon:' || $1 else 'alice' end,
			       case when w % 4 < 2 then 'session' else 'user' end, w
			from generate_series(1, $8::int) w
		)
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select issue, 100000 + row_number() over (partition by issue order by actor_id, at), 'comment.created',
		       jsonb_build_object('kind', kind, 'id', actor_id), '{}'::jsonb, false, now() - interval '1 day' + at * interval '1 minute'
		from rows`, project, parent.Key, child, sessions, writesPerPair, noisePerSession, unrelatedIssues, daemonAndPersons)
	apitest.SeedExec(t, tour.Database, "collect fixture statistics", `analyze events, issues, issue_sessions`)

	body := apitest.WantStatus(t, "read the timeline for the outside writes plan", tour.Serve(timelineRequest(t, parent.Key, "alice")), http.StatusOK)
	answer := timelineOf[timelineOutsideAnswer](t, body)
	if len(answer.OutsideWrites) != sessions || len(answer.child(t, child)) != sessions || answer.SignsIncomplete {
		t.Fatalf("the timeline has %d spans on the issue and %d on the child, signs_incomplete %t; want %d on each and a complete answer",
			len(answer.OutsideWrites), len(answer.child(t, child)), answer.SignsIncomplete, sessions)
	}
	sent := recorder.Matching(marker)
	if len(sent) != 1 {
		t.Fatalf("the timeline sent %d statements containing %q, want exactly one", len(sent), marker)
	}
	writes := explaintest.Statement(sent[0])

	eventRows := func(tb testing.TB, plan []byte) (scans int, read, matched float64, seq bool) {
		tb.Helper()
		for _, scan := range explaintest.ScanReads(tb, plan) {
			if scan.Relation != "events" || scan.Node.Loops == 0 {
				continue
			}
			scans++
			read += scan.RowsRead
			matched += scan.Node.Rows * scan.Node.Loops
			seq = seq || scan.Node.Type == "Seq Scan"
		}
		return scans, read, matched, seq
	}
	checkRows := func(tb testing.TB, plan []byte) {
		tb.Helper()
		if scans, read, matched, _ := eventRows(tb, plan); scans == 0 || read != wantRows || matched != wantRows {
			tb.Errorf("the plan ran %d scans of events, read %.0f event rows with those it filtered out and kept %.0f, want %d "+
				"read and kept:\n%s", scans, read, matched, wantRows, explaintest.Outline(tb, plan))
		}
	}
	eventIndexes := func(tb testing.TB, plan []byte) []string {
		tb.Helper()
		var indexes []string
		for _, node := range explaintest.Nodes(tb, plan) {
			if node.Relation == "events" {
				indexes = append(indexes, node.Type+" "+node.Index)
			}
		}
		return indexes
	}
	pool := tour.Database.Pool
	withoutIndex := explaintest.ExplainAfter(t, t.Context(), pool, []explaintest.Statement{{SQL: "drop index " + index}},
		writes, "force_custom_plan", "json")
	if _, read, _, seq := eventRows(t, withoutIndex); seq || read <= wantRows {
		t.Errorf("without %s the plan reads %.0f event rows (a sequential scan: %t), want the pairs' events through another "+
			"index, with the sessions' writes on other issues:\n%s", index, read, seq, explaintest.Outline(t, withoutIndex))
	}
	t.Logf("without %s the plan reads events by %q:\n%s", index, eventIndexes(t, withoutIndex), explaintest.Outline(t, withoutIndex))
	explaintest.RequireControlFails(t, "the outside writes read without its index", "the control",
		"the pairs' writes from the sessions' other events", withoutIndex, func(tb testing.TB) { checkRows(tb, withoutIndex) })

	indexKeys := explaintest.NewIndexKeys(pool)
	for _, mode := range explaintest.PlanCacheModes {
		t.Run(mode, func(t *testing.T) {
			plan := explaintest.ExplainBuffered(t, t.Context(), pool, writes, mode, "json")
			checkRows(t, plan)
			forbidden, _ := explaintest.UnprobedReads(t, indexKeys, plan, map[string]string{"events": index})
			if used := eventIndexes(t, plan); len(forbidden) != 0 || !slices.Equal(used, []string{"Index Scan " + index}) {
				t.Errorf("the writes must be read by one probe of %s for each pair, not %q: %v\n%s", index, used, forbidden,
					explaintest.Outline(t, plan))
			}
		})
	}
}
