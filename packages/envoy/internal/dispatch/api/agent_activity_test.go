package api

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// mainAgentLastActivityQuery is the statement main runs for the agents list's last activity,
// held here letter for letter as the oracle of the comparison below. It is a copy of the text
// this change replaced, not text built from the package's own constant: a statement built from
// that would move with it, and the two sides would agree however the read changed.
const mainAgentLastActivityQuery = `
		select actor->>'id', max(created_at)
		from events
		where actor->>'kind' = 'session'
			and actor->>'id' = any($1::text[])
		group by actor->>'id'
	`

// agentActivitySessions are the sessions the fixture below is read for: one with several
// events, one with a single event, one whose only events are not its own, and one the events
// table has never heard of. The last two are what the comparison rests on, because `cross join
// lateral` answers a session with no event no row, which is what the grouped read answered and
// what the caller's map needs.
var agentActivitySessions = []string{"planner", "reviewer", "quiet", "unknown"}

// newAgentActivityFixture writes events of a session actor, of a user actor and of a session
// nobody asked about, so that the statement has rows to leave out as well as rows to answer.
func newAgentActivityFixture(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('TEST', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('TEST-1', 'TEST', 1, 'Test issue', 'todo', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('TEST-1', 1, 'message.created', '{"kind":"session","id":"planner"}',  '{}', false, '2026-09-13T12:00:00Z'),
			('TEST-1', 2, 'message.created', '{"kind":"session","id":"planner"}',  '{}', false, '2026-09-13T14:00:00Z'),
			('TEST-1', 3, 'message.created', '{"kind":"session","id":"planner"}',  '{}', false, '2026-09-13T13:00:00Z'),
			('TEST-1', 4, 'message.created', '{"kind":"session","id":"reviewer"}', '{}', false, '2026-09-13T11:00:00Z'),
			('TEST-1', 5, 'message.created', '{"kind":"user","id":"quiet"}',       '{}', false, '2026-09-13T15:00:00Z'),
			('TEST-1', 6, 'message.created', '{"kind":"session","id":"other"}',    '{}', false, '2026-09-13T16:00:00Z')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("write the agent activity fixture: %v", err)
		}
	}
	return database
}

// agentActivityRows is one string per row of statement, sorted. Neither statement orders its
// rows and the caller reads the answer as a map, so the comparison is of the set of rows.
func agentActivityRows(t *testing.T, database *store.Store, statement string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, agentActivitySessions)
	if err != nil {
		t.Fatalf("run the agent activity statement: %v", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("read an agent activity row: %v", err)
		}
		got = append(got, fmt.Sprint(values...))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the agent activity rows: %v", err)
	}
	slices.Sort(got)
	return got
}

// The lateral read answers exactly what main's grouped read answered: the newest event of each
// session, no row for a session whose only events carry another actor kind, and no row for a
// session the events table has never heard of.
func TestTheAgentsLastActivityAnswersWhatMainsStatementDid(t *testing.T) {
	t.Parallel()
	database := newAgentActivityFixture(t)
	want := agentActivityRows(t, database, mainAgentLastActivityQuery)
	if len(want) != 2 {
		t.Fatalf("main's last activity answered %v; want the two sessions with events of their own", want)
	}
	if got := agentActivityRows(t, database, agentLastActivityQuery); !slices.Equal(got, want) {
		t.Fatalf("the last activity answered\n%v\nwant main's rows\n%v", got, want)
	}
}

// The last activity reaches events through events_session_actor_created_at_idx, the partial
// index on ((actor->>'id'), created_at desc) for a session actor, and reads it once for each
// session, stopping at that session's first row. Under the request role the index is read by
// dispatch_session_last_event (plan D6, form F3), as its owner, so the test holds two plans: the
// statement's under the request role, which calls the function once a session and reads each
// event it answers by events' primary key alone, and the plan of the function's body, read from
// pg_proc and run as its owner for one session, which reads the index keyed by the session and
// stops at one row. Naming the index alone decides nothing here: main's grouped read uses the
// same index, with the same condition, and reads every event of every listed session through it.
// The limit is what holds the read to one row a session, and the body's plan says so in the rows
// of the one node that reads events.
func TestTheAgentsLastActivityReadsEventsThroughTheSessionActorIndex(t *testing.T) {
	t.Parallel()
	database := newAgentActivityFixture(t)
	request := storetest.Request(t, database)
	keys := explaintest.NewIndexKeys(database.Pool)
	const lookup, index = "dispatch_session_last_event", "events_session_actor_created_at_idx"

	plan := requestPlanWithoutSeqScans(t, database, agentLastActivityQuery, agentActivitySessions)
	if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
		t.Errorf("the last activity reads %v, which no index serves:\n%s", unkeyed, plan)
	}
	if !planCallsFunction(t, plan, lookup) {
		t.Errorf("the last activity under the request role calls no %s:\n%s", lookup, plan)
	}
	keys.RequireIndexKeyed(t, plan, "events_pkey", "the last activity's read of each newest event", explaintest.CondRequired)
	root, raw := analyzePlan(t, request, agentLastActivityQuery, agentActivitySessions)
	calls := 0
	for _, node := range root.everyNode() {
		if node.FunctionName != lookup {
			continue
		}
		calls++
		if node.Loops != float64(len(agentActivitySessions)) {
			t.Errorf("the last activity calls %s %v times for %d sessions; want once a session:\n%s",
				lookup, node.Loops, len(agentActivitySessions), raw)
		}
	}
	if calls != 1 {
		t.Errorf("the last activity calls %s from %d nodes; want the lateral's one:\n%s", lookup, calls, raw)
	}

	// `Actual Rows` is the average over the loops, so a read that stops at one row answers at
	// most one; main's one grouped read answered every event it read.
	body := candidatePlanWithoutSeqScans(t, database, lookup, "planner")
	keys.RequireIndexKeyed(t, body, index, "the last activity, in "+lookup, explaintest.CondRequired)
	bodyRoot, bodyRaw := analyzePlan(t, database, lookupBody(t, database, lookup), "planner")
	read := 0
	for _, node := range bodyRoot.everyNode() {
		if node.IndexName != index {
			continue
		}
		read++
		if node.Loops != 1 || node.Rows > 1 {
			t.Errorf("%s reads events %v times, %v rows each; want one read of one row:\n%s", lookup, node.Loops, node.Rows, bodyRaw)
		}
	}
	if read != 1 {
		t.Errorf("%s reads events through %s %d times; want its one read:\n%s", lookup, index, read, bodyRaw)
	}
}
