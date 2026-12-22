package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A implements; B, the task that merges, needs A, and its last step is the owner's acceptance.
// Plan validation takes both lines below for a task with no implementer (plan/validate_steps.go
// reads no order of its steps but a step of the type implementation). B reaches its acceptance,
// and the owner signs it off. The sign-off of a task that implements nothing writes as its passed
// head what the task joined: the head its join recorded (record.PlanTask.JoinedHead, written at the
// end of its join, task_copy.go's taskJoined): its needs' merged work, or the base head its branch
// started at where the join merged nothing in. A task with no implementer must need a task
// (plan/validate_steps.go's noImplementer), so every such task joins. The sign-off is taken and
// moves B past its acceptance (LEGION, 2026-12-19 06:55:33Z).
//
//   - The planner before the acceptance, no pull request: a person merges A's pull request into
//     main before B's join ends, so the outbox opens no pull request for B
//     (daemon/outbox_task_branch.go's openTaskPullRequest); B's planner reports its plan and names
//     no commit (the route asks a commit of the implementer, the merger and a deployment's roles
//     alone, api/handoff.go). Nothing but the joined head names a head, and an empty one is what
//     record.Store.SetPassedHead refuses.
//   - The acceptance B's only step: no step stands before it, so the sign-off accepts no report
//     (acceptedReport).
//
// The control is a task that implements: its sign-off keeps its own implementation's passed head,
// which the acceptance does not rewrite. Before its sign-off B's joined head is moved off that
// head, as a later join would move it, so a sign-off that wrote the joined head as the passed head
// of a task that implements shows here.
//
// B's pull request row is deleted as the state openTaskPullRequest leaves when it opens none; every
// other step goes through the engine.
func TestTheOwnersSignOffOfATaskThatImplementsNothingMovesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		steps      []string
		agents     []claim.Agent
		noPull     bool
		planner    bool
		implements bool
	}{
		{name: "the planner before the acceptance, no pull request", steps: []string{"planner", "acceptance:owner"},
			agents: []claim.Agent{"planner-b", "owner"}, noPull: true, planner: true},
		{name: "the acceptance its only step", steps: []string{"acceptance:owner"}, agents: []claim.Agent{"owner"}},
		{name: "control: a task that implements", steps: []string{"implementer", "acceptance:owner"},
			agents: []claim.Agent{"impl-b", "owner"}, implements: true},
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
			implemented := ""
			if tc.implements {
				deliverStart(t, f.pool, f.issue.Key, "b", claim.RoleImplementer)
				done := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-b", "b", "")
				// The commit is B's joined head, which the join recorded holding A at head-a: the
				// implementer's completion must name a head that holds each input it reads.
				joined := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"].JoinedHead
				done.Commit, done.HandoffRecord, implemented = joined, "b-impl", joined
				done.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "b", claim.RoleImplementer).Entry.Entry
				mustTake(t, "B's implementation", completeRaw(t, f.pool, f.engine, "b-impl", done))
				passed := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					return record.NewStore().SetJoinedHeads(t.Context(), tx, f.issue.Key, f.issue.Generation, "b", "head-b-rejoined", passed.JoinedInputs)
				})
			}
			at := stepPlace(len(tc.steps))
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
			pull, held := pullRequestsOf(t, f.pool, f.issue.Key)[f.pulls["b"].Number]
			t.Logf("before the sign-off: issue in %s; B = state %s, place %+v, wait %q, passed head %q, joined head %q; B's pull request held %t",
				issueAt(t, f.pool, f.issue.Key), before.State, before.Place, before.StepWait, before.PassedHead, before.JoinedHead, held)
			if before.State != record.TaskRunning || before.Place != at || before.StepWait != record.StepWaitNone {
				t.Fatalf("B before the sign-off = state %s, place %+v, wait %q; want it running at its acceptance %+v",
					before.State, before.Place, before.StepWait, at)
			}
			if before.JoinedHead == "" {
				t.Fatalf("B before the sign-off joined no head; want the head its join recorded")
			}
			want := before.JoinedHead
			if tc.implements {
				want = implemented
				if before.PassedHead != implemented || before.JoinedHead == implemented {
					t.Fatalf("B before the sign-off = passed head %q, joined head %q; want %q passed and another head joined",
						before.PassedHead, before.JoinedHead, implemented)
				}
			}
			commit := want
			if !tc.implements && held {
				commit = pull.HeadSHA
			}
			by, generation, entry := treeArchitectsRead(t, f.pool, f.engine, f.issue.Key)
			result, err := factAnswered(t, f, "sign-off-b", intake.SignOff{Issue: f.issue.Key, By: by, Generation: generation, Entry: entry, Task: "b", Commit: commit})
			after := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
			t.Logf("after the sign-off: error %v; refusal %+v; issue in %s; B = state %s, place %+v, wait %q, passed head %q, joined head %q",
				err, result.Refusal, issueAt(t, f.pool, f.issue.Key), after.State, after.Place, after.StepWait, after.PassedHead, after.JoinedHead)
			if err != nil || result.Refusal != nil {
				t.Fatalf("the owner's sign-off of B was not taken: error %v, refusal %+v", err, result.Refusal)
			}
			if after.State == record.TaskRunning && after.Place == at && after.StepWait == record.StepWaitNone {
				t.Fatalf("the owner's sign-off of B left it running at its acceptance %+v with no wait", at)
			}
			if after.PassedHead != want {
				t.Fatalf("B's passed head after the sign-off = %q, want %q (implements %t)", after.PassedHead, want, tc.implements)
			}
		})
	}
}
