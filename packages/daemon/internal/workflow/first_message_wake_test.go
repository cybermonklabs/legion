package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestAFirstKeptMessageStartsTheAbsentFutureRoleWithoutWork(t *testing.T) {
	// Not parallel: the real lock hook captures the first kept message's take.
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
			var took [][]string
			restore := treelock.UseHooks(treelock.Hooks{AfterTake: func(_ context.Context, scope treelock.Scope, roots []string) error {
				if scope.Kind == treelock.KindTrees {
					took = append(took, slices.Clone(roots))
				}
				return nil
			}})
			defer restore()
			// The same report replay must not queue a second process.
			rig.apply("first-message", fact)
			if len(took) != 1 || !slices.Equal(took[0], []string{"LEGION-208"}) {
				t.Fatalf("kept wake for absent %s took trees %v, want just the recorded issue's tree", role, took)
			}
			rig.apply("first-message-replayed", fact)
			starts := wakeStarts(t, rig.pool)
			if len(starts) != 1 || starts[0].Role != role || starts[0].Task != "" {
				t.Fatalf("start rows = %+v, want one taskless start of %s", starts, role)
			}
		})
	}
}

func TestAFirstMessageWakeStartsOnlyAKeptAssignedLiveRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		steps      []string
		agents     []claim.Agent
		kept       bool
		state      record.TaskState
		wantStarts int
	}{
		{name: "kept and assigned", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, kept: true, state: record.TaskRunning, wantStarts: 1},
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
			if starts := wakeStarts(t, rig.pool); len(starts) != tc.wantStarts {
				t.Fatalf("start rows = %+v, want %d", starts, tc.wantStarts)
			}
		})
	}
}

// A queued start this build cannot read is present: it may be the role's first-message start
// itself, so a later kept message queues no second one behind it.
func TestAFirstMessageWakeQueuesNoStartBehindAStartThisBuildCannotRead(t *testing.T) {
	t.Parallel()
	rig := newWakeRigOn(t, func(pool *pgxpool.Pool) {
		seedTasks(t, pool, "LEGION-208", wakeIssueGeneration, planTask{
			id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"},
			state: record.TaskRunning, place: stepPlace(1),
		})
	})
	token := wakeToken(t, claim.RoleTester)
	rig.apply("first-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), Report: "first-message", Kept: true, At: wakeAt})
	ctx := context.Background()
	tag, err := rig.pool.Exec(ctx, `update outbox set payload = payload || '{"crit":["zz-unknown"]}'::jsonb
		where kind = 'supervise' and payload->>'op' = 'start'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make the first-message start unreadable: %d rows, %v", tag.RowsAffected(), err)
	}
	tx, err := rig.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	records := record.NewStore()
	issue, err := records.Issue(ctx, tx, "LEGION-208")
	if err != nil || issue == nil {
		t.Fatalf("read LEGION-208: %v, %v", issue, err)
	}
	run, err := records.RoleRun(ctx, tx, token, *issue, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Queued) != 1 || run.Queued[0].Unreadable == nil {
		t.Fatalf("the tester's run = %+v, want its one queued row unreadable", run.Queued)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	rig.apply("second-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), Report: "second-message", Kept: true, At: wakeAt})
	if starts := wakeStarts(t, rig.pool); len(starts) != 1 {
		t.Fatalf("start rows = %+v, want only the start this build cannot read", starts)
	}
}

// TestAFirstMessageToATokenTwoRunningTasksNameStartsOnlyOneAgent pins the rule for a token that
// steps of two running tasks name (several running tasks may name one claim): the first message
// starts the claim only when every such step has one agent (plan.Agent), the agent of a key, which
// every step of that key shares in any task, and the start names that agent. Steps with no key
// are two agents that hold the claim's name in turn, and a taskless start names one agent, the
// claim's session's, so it starts nothing: the message stays in Envoy's keep, and reaches the
// claim once the daemon starts one of those steps.
func TestAFirstMessageToATokenTwoRunningTasksNameStartsOnlyOneAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		tester    string
		wantAgent string
	}{
		{name: "one agent of a key", tester: "tester:qa", wantAgent: "key:qa"},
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
			rows, err := rig.pool.Query(t.Context(), `select payload->>'role', coalesce(payload->>'agent', '') from outbox
				where kind = 'supervise' and payload->>'op' = 'start' order by id`)
			if err != nil {
				t.Fatal(err)
			}
			var agents []string
			for rows.Next() {
				var role, agent string
				if err := rows.Scan(&role, &agent); err != nil {
					t.Fatal(err)
				}
				if role != string(claim.RoleTester) {
					t.Fatalf("a start of %s, want none but the tester's", role)
				}
				agents = append(agents, agent)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			switch {
			case tc.wantAgent == "" && len(agents) != 0:
				t.Fatalf("tester starts naming agents %q, want none: two agents hold the claim's name", agents)
			case tc.wantAgent != "" && (len(agents) != 1 || agents[0] != tc.wantAgent):
				t.Fatalf("tester starts naming agents %q, want one naming %s", agents, tc.wantAgent)
			}
		})
	}
}
