//go:build testhooks

package conversations_test

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	apiaccess "github.com/cybermonklabs/legion/dispatch/internal/api/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/explaintest"
)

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

func TestTheAgentsOpenAsksAreReadThroughTheirAuthorsIndex(t *testing.T) {
	t.Parallel()
	database := newAgentActivityFixture(t)
	credential, err := access.CredentialArgument(model.Actor{Kind: "user", ID: "alice", Credential: &model.Credential{Scopes: model.Scopes}})
	if err != nil {
		t.Fatalf("write the reader's argument: %v", err)
	}
	plan := apitest.PlanWithoutSeqScans(t, database, apiaccess.AgentOpenAsksQueryForTest, agentActivitySessions, credential)
	explaintest.NewIndexKeys(database.Pool).RequireIndexKeyed(t, plan, "asks_session_author_created_at_id_idx", "the open asks", explaintest.CondRequired)
}

// If this test fails because it is brittle, delete it.
func TestTheAgentsLastActivityReadsEventsThroughTheSessionActorIndex(t *testing.T) {
	t.Parallel()
	database := newAgentActivityFixture(t)
	if _, err := database.Pool.Exec(context.Background(), `insert into events (seq, type, actor, payload, notify, created_at) values
		(0, 'check_in.reminded', '{"kind":"session","id":"planner"}', '{"issue":"TEST-1"}', false, '2026-09-13T17:00:00Z')`); err != nil {
		t.Fatalf("write the reminder: %v", err)
	}
	plan := apitest.PlanWithoutSeqScans(t, database, apiaccess.AgentLastActivityQueryForTest, agentActivitySessions)
	if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
		t.Errorf("the last activity reads %v, which no index serves:\n%s", unkeyed, plan)
	}
	const index = "events_session_actor_created_at_idx"
	explaintest.NewIndexKeys(database.Pool).RequireIndexKeyed(t, plan, index, "the last activity", explaintest.CondRequired)

	root, raw := apitest.AnalyzePlan(t, database, apiaccess.AgentLastActivityQueryForTest, agentActivitySessions)
	read := 0
	for _, node := range root.EveryNode() {
		if node.IndexName != index {
			continue
		}
		read++
		if node.Loops != float64(len(agentActivitySessions)) || node.Rows > 1 {
			t.Errorf("the last activity reads events %v times for %d sessions, %v rows each; want one read a session of one row:\n%s",
				node.Loops, len(agentActivitySessions), node.Rows, raw)
		}
	}
	if read != 1 {
		t.Errorf("the last activity reads events through %s %d times; want the lateral's one read:\n%s", index, read, raw)
	}
}
