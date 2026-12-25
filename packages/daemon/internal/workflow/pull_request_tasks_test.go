package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func seedTaskBranch(t *testing.T, pool *pgxpool.Pool, key, task, branch string) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update plan_tasks t set branch = $3 from issues i
		where i.key = t.issue and t.generation = i.generation and t.issue = $1 and t.task = $2`, key, task, branch)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("give task %s of %s the branch %s: %d rows, %v", task, key, branch, tag.RowsAffected(), err)
	}
}

func pullRequestsOf(t *testing.T, pool *pgxpool.Pool, key string) map[int]record.PullRequest {
	t.Helper()
	var prs []record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		prs, err = record.NewStore().TaskPullRequests(t.Context(), tx, key)
		return err
	})
	byNumber := make(map[int]record.PullRequest, len(prs))
	for _, pr := range prs {
		byNumber[pr.Number] = pr
	}
	return byNumber
}

func assertOpen(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, after string) {
	t.Helper()
	if issue := issueOf(t, pool, engine, key); issue.Phase == phase.Done || issue.Status == "done" {
		t.Fatalf("after %s %s stands in %s at status %s, want it open: no fact of a stopped task's pull request closes it", after, key, issue.Phase, issue.Status)
	}
}

func TestASettlementTellsItsOwnTasksAgentsOfTheSameRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		stopped  bool
		released bool
	}{
		{name: "the running reviewer is told"},
		{name: "the stopped reviewer is told", stopped: true},
		{name: "the woken reviewer is excluded", released: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			setWakeIssuePhase(t, rig.pool, phase.Reviewing)
			state := record.TaskRunning
			if tc.stopped {
				state = record.TaskStopped
			}
			seedTasks(t, rig.pool, "LEGION-208", wakeIssueGeneration,
				planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-a", "reviewer-a"}, state: state, place: stepPlace(2)},
				planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-b", "reviewer-b"}, state: record.TaskRunning, place: stepPlace(2)})
			seedTaskBranch(t, rig.pool, "LEGION-208", "a", "legion/LEGION-208")
			seedTaskBranch(t, rig.pool, "LEGION-208", "b", "legion/LEGION-208.b")
			for place, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
				seedPhase(t, rig.pool, record.PhaseRow{Issue: "LEGION-208", Role: role, StepTask: "b", StepPlace: place + 1,
					Claim: agentClaim(t, "LEGION-208", claim.Agent(string(role)+"-b")), Entry: 2})
			}
			reviewer := agentClaim(t, "LEGION-208", "reviewer-a")
			if tc.released {
				if _, err := rig.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation,
					session, session_file, state, suspended_by, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
					values ($1, $2, 'LEGION-208', 'LEGION-208', 'reviewer', 1, 'session-reviewer-a', '', 'suspended', 'released', $3, 0, 0, 0, 0)`,
					string(reviewer), wakeProjectToken(t), wakeIssueGeneration); err != nil {
					t.Fatalf("seed the released reviewer-a claim: %v", err)
				}
			}

			mustTake(t, "the settlement of a's pull request", rig.apply("a-settled", settlement("head1", "build")))

			body := toldBody("CI settled at head1: \"build\" failed")
			want := []record.RoleMessage{{Role: roleToken(t, claim.RoleArchitect), Body: body}}
			if !tc.released {
				want = append(want, record.RoleMessage{Role: string(reviewer), Body: body})
			}
			want = append(want, record.RoleMessage{Role: string(agentClaim(t, "LEGION-208", "implementer-a")), Body: body})
			assertRoleMessages(t, rig.pool, "LEGION-208", want)
			starts := superviseRowsOf(t, rig.pool, "LEGION-208", "start")
			if tc.released {
				if len(starts) != 1 || starts[0].Role != claim.RoleReviewer || starts[0].Claim != reviewer {
					t.Fatalf("the settlement's starts = %+v, want reviewer-a's claim %s alone", starts, reviewer)
				}
			} else if len(starts) != 0 {
				t.Fatalf("the unwoken settlement's starts = %+v, want none", starts)
			}
			tasks := tasksOf(t, rig.pool, rig.engine, "LEGION-208")
			assertTask(t, tasks, "a", state, stepPlace(2))
			assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))
		})
	}
}
