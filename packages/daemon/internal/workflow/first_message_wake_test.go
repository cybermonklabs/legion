package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAFirstKeptMessageRecordsTheWakeWithoutStartingAnAbsentFutureRole(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		t.Run(string(role), func(t *testing.T) {
			rig := newWakeRigOn(t, func(pool *pgxpool.Pool) {
				seedTasks(t, pool, "LEGION-208", wakeIssueGeneration, planTask{
					id: "a", steps: []string{"implementer", "tester", "reviewer"},
					agents: []claim.Agent{"implementer", "tester", "reviewer"},
					state:  record.TaskRunning, place: stepPlace(1),
				})
			})
			token := wakeToken(t, role)
			fact := intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), Report: "first-message", Kept: true, At: wakeAt}
			rig.apply("first-message", fact)
			rig.apply("first-message-replayed", fact)
			receipts, err := intake.Applied(t.Context(), rig.pool, "api", []string{"first-message", "first-message-replayed"})
			if err != nil || !receipts["first-message"] || !receipts["first-message-replayed"] {
				t.Fatalf("first-message receipt and replay = %v, %v", receipts, err)
			}
			if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
				t.Fatalf("the kept message directly queued %+v for %s before the task could start", starts, role)
			}
		})
	}
}

func TestFirstMessageSourceDoesNotStartAProcessFromTheLegacyPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		steps  []string
		agents []claim.Agent
		kept   bool
		state  record.TaskState
	}{
		{name: "kept and assigned", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, kept: true, state: record.TaskRunning},
		{name: "unkept", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, state: record.TaskRunning},
		{name: "role not in task", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, kept: true, state: record.TaskRunning},
		{name: "task stopped", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, kept: true, state: record.TaskStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRigOn(t, func(pool *pgxpool.Pool) {
				seedTasks(t, pool, "LEGION-208", wakeIssueGeneration, planTask{
					id: "a", steps: tc.steps, agents: tc.agents, state: tc.state, place: stepPlace(1),
				})
			})
			token := wakeToken(t, claim.RoleTester)
			fact := intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), Report: "first-message", Kept: tc.kept, At: wakeAt}
			rig.apply("first-message", fact)
			if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
				t.Fatalf("first-message source processing queued %+v", starts)
			}
		})
	}
}

func TestFirstMessageSourceDoesNotChooseTheAgentForTwoTasks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		tester string
	}{
		{name: "one agent of a key", tester: "tester:qa"},
		{name: "two agents of steps with no key", tester: "tester"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRigOn(t, func(pool *pgxpool.Pool) {
				tasks := make([]planTask, 0, 2)
				for _, id := range []string{"a", "b"} {
					tasks = append(tasks, planTask{id: id, steps: []string{"implementer:" + id, tc.tester},
						agents: []claim.Agent{claim.Agent("implementer-" + id), "tester"}, state: record.TaskRunning, place: stepPlace(1)})
				}
				seedTasks(t, pool, "LEGION-208", wakeIssueGeneration, tasks...)
			})
			token := wakeToken(t, claim.RoleTester)
			rig.apply("first-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), Report: "first-message", Kept: true, At: wakeAt})
			if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
				t.Fatalf("first-message source processing chose an agent and queued %+v", starts)
			}
		})
	}
}
