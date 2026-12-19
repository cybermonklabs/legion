package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A implements; B, the task that merges, needs A and implements nothing, and its last step is the
// owner's acceptance. Plan validation takes both lines below for a task with no implementer
// (plan/validate_steps.go reads no order of its steps but a step of the type implementation). B
// reaches its acceptance, and the owner signs it off. The sign-off moves B on: it is taken and B
// leaves its acceptance.
//
//   - The planner before the acceptance, no pull request: a person merges A's pull request into
//     main before B's join ends, so B's branch holds nothing main lacks and the outbox opens no pull
//     request for B (daemon/outbox_task_branch.go's openTaskPullRequest); B's planner reports its
//     plan and names no commit (the route asks a commit of the implementer, the merger and a
//     deployment's roles alone, api/handoff.go, and the planner's role says to complete with the
//     plan as report). The sign-off's head is then the planner's row's commit, no reviewer's
//     decision, no pull request head: empty, which record.Store.SetPassedHead refuses, failing the
//     fact (workflow/engine_transition.go's head block).
//   - The acceptance B's only step: acceptedRoleOn asks a step before the acceptance and fails the
//     fact where there is none (workflow/engine_acceptance.go).
//
// B's pull request row is deleted as the state openTaskPullRequest leaves when it opens none; every
// other step goes through the engine.
func TestTheOwnersSignOffOfATaskThatImplementsNothingMovesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		steps   []string
		agents  []claim.Agent
		noPull  bool
		planner bool
	}{
		{name: "the planner before the acceptance, no pull request", steps: []string{"planner", "acceptance:owner"},
			agents: []claim.Agent{"planner-b", "owner"}, noPull: true, planner: true},
		{name: "the acceptance its only step", steps: []string{"acceptance:owner"}, agents: []claim.Agent{"owner"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: tc.steps, agents: tc.agents, needs: []string{"a"}, state: record.TaskWaiting})
			if tc.noPull {
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					return record.NewStore().DeletePullRequest(t.Context(), tx, f.pulls["b"].Repo, f.pulls["b"].Number)
				})
			}
			mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
			if tc.noPull {
				pullA := f.pulls["a"]
				mustTake(t, "a person's merge of A's pull request into main", applyFactsRaw(t, f.pool, f.engine)("merged-a", intake.PullRequestMerged{
					Repo: pullA.Repo, Number: pullA.Number, HeadSHA: "head-a", MergeSHA: "merge-a", Base: "main", MergedAt: stepClock.Add(time.Hour)}))
			}
			joinsEndAll(t, f.pool, f.engine)
			if tc.planner {
				deliverStart(t, f.pool, f.issue.Key, "b", claim.RolePlanner)
				planned := completedBy(t, f.issue.Key, claim.RolePlanner, "planner-b", "b", "")
				planned.Commit, planned.HandoffRecord = "", "b-plan"
				planned.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "b", claim.RolePlanner).Entry.Entry
				mustTake(t, "B's planner's plan, naming no commit", completeRaw(t, f.pool, f.engine, "b-plan", planned))
			}
			at := stepPlace(len(tc.steps))
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
			_, held := pullRequestsOf(t, f.pool, f.issue.Key)[f.pulls["b"].Number]
			t.Logf("before the sign-off: issue in %s; B = state %s, place %+v, wait %q; B's pull request held %t",
				issueAt(t, f.pool, f.issue.Key), before.State, before.Place, before.StepWait, held)
			if before.State != record.TaskRunning || before.Place != at || before.StepWait != record.StepWaitNone {
				t.Fatalf("B before the sign-off = state %s, place %+v, wait %q; want it running at its acceptance %+v",
					before.State, before.Place, before.StepWait, at)
			}
			by, generation, entry := treeArchitectsRead(t, f.pool, f.engine, f.issue.Key)
			result, err := factAnswered(t, f, "sign-off-b", intake.SignOff{Issue: f.issue.Key, By: by, Generation: generation, Entry: entry, Task: "b"})
			after := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
			t.Logf("after the sign-off: error %v; refusal %+v; issue in %s; B = state %s, place %+v, wait %q, passed head %q",
				err, result.Refusal, issueAt(t, f.pool, f.issue.Key), after.State, after.Place, after.StepWait, after.PassedHead)
			if err != nil || result.Refusal != nil || (after.State == record.TaskRunning && after.Place == at) {
				t.Fatalf("the owner's sign-off of B did not move it: error %v, refusal %+v, B still at %+v", err, result.Refusal, after.Place)
			}
		})
	}
}

// factAnswered applies fact under id as applyFactsRaw does, but answers its error rather than
// failing the test on it.
func factAnswered(t *testing.T, f *attestationFixture, id string, fact intake.Fact) (intake.Result, error) {
	t.Helper()
	bootBefore(t, f.pool, f.engine)
	withCoreEvents(f.pool, f.engine)
	return intake.ApplyFact(context.Background(), countedFixturePool(f.pool), "api", id, fact, f.engine, admissionStub{})
}
