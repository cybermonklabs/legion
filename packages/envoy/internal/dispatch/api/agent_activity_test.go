package api

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const mainAgentLastActivityQuery = `
		select actor->>'id', max(created_at)
		from events
		where actor->>'kind' = 'session'
			and actor->>'id' = any($1::text[])
		group by actor->>'id'
	`

var agentActivitySessions = []string{"planner", "reviewer", "quiet", "unknown"}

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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
func TestTheAgentsLastActivityReadsEventsThroughTheSessionActorIndex(t *testing.T) {
	t.Parallel()
	database := newAgentActivityFixture(t)
	for _, read := range []struct {
		name, statement string
		arguments       []any
	}{
		{"the last activity", agentLastActivityQuery, []any{agentActivitySessions}},
		{"the known sessions", knownSessionsStatement, []any{agentActivitySessions, access.VisibilityArgument(everyProjectViewer)}},
	} {
		plan := planAsRequest(t, database, read.statement, read.arguments...)
		requireEventsByKeys(t, plan, read.name, "dispatch_session_last_event_keys")
	}

	control := planAsRequest(t, database, mainAgentLastActivityQuery, agentActivitySessions)
	explaintest.RequireControlFails(t, "main's last activity as a request", "the control",
		"a search by the session's id from a walk of the log", control, func(t testing.TB) {
			explaintest.NewIndexKeys(database.Pool).RequireIndexKeyed(t, control, "events_session_actor_created_at_idx",
				"main's last activity", explaintest.CondRequired)
		})
}
