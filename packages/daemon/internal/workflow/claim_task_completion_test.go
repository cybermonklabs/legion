package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A completion that names no task is of the task whose step the entry it carries runs
// (record.ClaimTaskOf over intake.HandoffComplete.Entry), never of the step its claim's agent name
// runs. Tasks a and b each stand at their implementer's step with the names record.NameAgents
// gives them: a's agent is named for the role, `implementer`, and b's, the second agent of the
// role, has no name, so both run on the role's own claim, whose token ends in the name of a's
// agent. The implementer's row of a's step stands on entry 1 and the row of b's on entry 2. The
// completion of the role's own claim at entry 2 moves b to its review and leaves a implementing;
// the one at entry 1 then moves a.
//
// The fault it catches is the completion's task read from its claim's agent name (its control:
// completionScope reading record.Issue.StepOfAgent of the fact's agent, a's, under which the
// completion at b's entry is read on a, whose row stands on entry 1, and is refused as of an entry
// the row does not stand on, so b does not move).
func TestACompletionOfTheRolesOwnClaimIsOfTheTaskItsEntryRuns(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"", ""}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "a", "b")
	own := agentClaim(t, root.Key, claim.Agent(claim.RoleImplementer))
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: own, Entry: 1, StepTask: "a", StepPlace: 1, EntryRaisedAt: stepClock})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: own, Entry: 2, StepTask: "b", StepPlace: 1, EntryRaisedAt: stepClock})
	completion := func(task string, entry int64) intake.HandoffComplete {
		return intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: claim.RoleImplementer, Claim: own, Entry: entry,
			Summary: "done", Commit: "head-" + task, HandoffRecord: "implementer-" + task, HandoffVersion: 1}
	}
	apply := applyFacts(t, pool, engine)

	mustTake(t, "the completion at b's entry", apply("b-implemented", completion("b", 2)))
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))

	mustTake(t, "the completion at a's entry", apply("a-implemented", completion("a", 1)))
	assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(2))
}

// A completion of a record whose key is no issue key (claim.IsIssueKey refuses LEGION-ONE, as it
// refuses the keys the admit tests write) is read on the one task of its plan of one task where it
// names no task and no entry, as every completion of the role's own claim is: the claim it names,
// the role's name alone, names no agent of a key, and such a key builds no claim token at all. The
// planner's completion of LEGION-ONE, whose project's default steps run as task default at the
// planner's step, is read on task default.
//
// The fault it catches is the fallback to a plan's one task read only for a record whose key is an
// issue key: a test of the role's own claim (record.ClaimWork.RolesOwnClaim) that answers false
// where claim.IsIssueKey refuses the issue's key, under which the completion is read on no task,
// and the handoff refuses it as of no step of the plan, HANDOFF_NOT_CURRENT_PHASE.
func TestACompletionOfARecordWhoseKeyIsNoIssueKeyIsOfItsPlansOneTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	const key = "LEGION-ONE"
	seedIssue(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key,
		Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	roles := plan.BuiltinRoles()
	var steps []record.PlanStep
	for i, role := range []string{"planner", "implementer", "reviewer"} {
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: plan.DefaultTask, Position: i + 1, Role: role,
			Type: roles[role].Type, Agent: claim.Agent(role)})
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPlan(t.Context(), tx, record.PlanVersion{Issue: key, Generation: 1, Source: record.PlanSourceDefault, GivenAt: stepClock},
			[]record.PlanTask{{Issue: key, Generation: 1, Task: plan.DefaultTask, BlockText: "The project's default steps.", StepsByDefault: true,
				State: record.TaskRunning, Place: stepPlace(1)}}, steps)
	})

	var s TaskScope
	var ok bool
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		s, ok, err = engine.completionScope(ctx, tx, *issue, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RolePlanner,
			Claim: "planner", Summary: "planned", HandoffRecord: "plan", HandoffVersion: 1})
		return err
	}); err != nil {
		t.Fatalf("read the scope of the planner's completion of %s: %v", key, err)
	}
	if !ok || s.walk.Task != plan.DefaultTask {
		t.Fatalf("the planner's completion of %s is read on task %q (%t), want task %s, its plan's one task", key, s.walk.Task, ok, plan.DefaultTask)
	}
}
