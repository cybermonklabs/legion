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

// The owner's sign-off of a task that implements nothing never leaves its joined inputs beside an
// empty joined head. A implements; B, the task that merges, needs A, implements nothing, and its
// last step is the owner's acceptance: the task the copy's joined-head field reads, whose joined
// inputs stand only beside a joined head (ProgressJoinedHead.lean's InputsJ). Every step up to the
// sign-off goes through the engine: A's implementation, B's start and join, whose end writes B's
// joined head and its input A (taskJoined), the completion of the step before B's acceptance, and
// the sign_off route's fact. The sign-off's pass (engine_transition.go's head block) writes one
// head, first as B's passed head (SetPassedHead), then as its joined head beside the inputs B's
// join wrote (SetJoinedHeads).
//
//   - The tester before the acceptance attests A at B's joined head, and the sign-off writes it.
//   - The planner before the acceptance names no commit (the route asks one of the implementer, the
//     merger and a deployment's roles alone, api/handoff.go), and B's pull request, the one Legion
//     opens for a task that implements nothing, names the head the sign-off writes.
//   - The planner names no commit and B has no pull request: a person merged A's pull request into
//     main before B's join, so B's branch holds nothing main lacks and the outbox opens none
//     (daemon/outbox_task_branch.go's openTaskPullRequest), which the deleted row stands for. Every
//     source of the sign-off's head is empty, so the joined head would be written empty beside B's
//     joined inputs here if anywhere. SetPassedHead refuses the empty head (record/attestations.go)
//     before SetJoinedHeads runs, so the fact fails and its transaction writes nothing: B keeps the
//     head and the inputs its join wrote. A sign-off taken there must write a head that is not empty.
//
// Its control: SetPassedHead taking an empty head (its refusal removed), under which the third
// case's sign-off is taken and writes B's joined inputs beside the joined head "", and the test
// fails on that pair.
func TestTheSignOffOfATaskThatImplementsNothingLeavesNoJoinedInputsWithoutAHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		first  claim.Role
		agent  claim.Agent
		noPull bool
	}{
		{name: "the tester attests at the joined head", first: claim.RoleTester, agent: "tester-b"},
		{name: "the planner names no commit, and the pull request names the head", first: claim.RolePlanner, agent: "planner-b"},
		{name: "the planner names no commit, and B has no pull request", first: claim.RolePlanner, agent: "planner-b", noPull: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{string(tc.first), "acceptance:owner"}, agents: []claim.Agent{tc.agent, "owner"},
					needs: []string{"a"}, state: record.TaskWaiting})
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
			joined := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
			if joined.JoinedHead == "" || joined.JoinedInputs["a"] != "head-a" {
				t.Fatalf("B's join wrote joined head %q and inputs %v; want a head and A at head-a", joined.JoinedHead, joined.JoinedInputs)
			}
			deliverStart(t, f.pool, f.issue.Key, "b", tc.first)
			done := completedBy(t, f.issue.Key, tc.first, tc.agent, "b", "")
			done.Commit, done.HandoffRecord = "", "b-"+string(tc.first)
			if tc.first == claim.RoleTester {
				done.Verdict, done.Commit = "pass", joined.JoinedHead
			}
			done.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "b", tc.first).Entry.Entry
			mustTake(t, "B's "+string(tc.first)+" step", completeRaw(t, f.pool, f.engine, "b-"+string(tc.first), done))
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
			if before.State != record.TaskRunning || before.Place != stepPlace(2) || before.StepWait != record.StepWaitNone {
				t.Fatalf("B before the sign-off = state %s, place %+v, wait %q; want it running at its acceptance %+v",
					before.State, before.Place, before.StepWait, stepPlace(2))
			}
			by, generation, entry := treeArchitectsRead(t, f.pool, f.engine, f.issue.Key)
			result, err := signOffAnswered(t, f, intake.SignOff{Issue: f.issue.Key, By: by, Generation: generation, Entry: entry, Task: "b"})
			after := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
			t.Logf("the sign-off: error %v, refusal %+v; B before = passed head %q, joined head %q, inputs %v; after = state %s, place %+v, wait %q, passed head %q, joined head %q, inputs %v",
				err, result.Refusal, before.PassedHead, before.JoinedHead, before.JoinedInputs,
				after.State, after.Place, after.StepWait, after.PassedHead, after.JoinedHead, after.JoinedInputs)
			if len(after.JoinedInputs) > 0 && after.JoinedHead == "" {
				t.Fatalf("the sign-off left B, which implements nothing, with joined inputs %v and no joined head", after.JoinedInputs)
			}
			taken := err == nil && result.Refusal == nil
			switch {
			case taken && (after.JoinedHead == "" || after.PassedHead != after.JoinedHead || after.JoinedInputs["a"] != "head-a"):
				t.Fatalf("the sign-off wrote B's passed head %q and joined head %q beside inputs %v; want one head that is not empty, beside A at head-a",
					after.PassedHead, after.JoinedHead, after.JoinedInputs)
			case taken && !tc.noPull && after.JoinedHead != joined.JoinedHead:
				t.Fatalf("the sign-off wrote B's joined head %q; want %q, the head the %s's report and B's pull request name",
					after.JoinedHead, joined.JoinedHead, tc.first)
			case !taken && !tc.noPull:
				t.Fatalf("the sign-off of B, which has a head to write, was not taken: error %v, refusal %+v", err, result.Refusal)
			case !taken && (after.PassedHead != before.PassedHead || after.JoinedHead != before.JoinedHead || len(after.JoinedInputs) != len(before.JoinedInputs) ||
				after.JoinedInputs["a"] != before.JoinedInputs["a"]):
				t.Fatalf("the sign-off was not taken (error %v, refusal %+v) and still changed B's heads: passed %q, joined %q, inputs %v; want them as before",
					err, result.Refusal, after.PassedHead, after.JoinedHead, after.JoinedInputs)
			}
		})
	}
}

// signOffAnswered applies fact, a sign-off, as applyFactsRaw applies a fact, but answers its error
// rather than failing the test on it: the fact a head block refuses fails, and its transaction writes
// nothing.
func signOffAnswered(t *testing.T, f *attestationFixture, fact intake.SignOff) (intake.Result, error) {
	t.Helper()
	bootBefore(t, f.pool, f.engine)
	result, err := intake.ApplyFact(context.Background(), countedFixturePool(f.pool), "api", "sign-off-"+fact.Task, fact, f.engine, admissionStub{})
	if err == nil {
		factLeft(t, f.pool)
	}
	return result, err
}
