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

// The owner's sign-off of a task that implements nothing passes, in order, the head the step it
// accepts names (its commit, or the reviewer's approved head), else the head of the task's own pull
// request, else, last, the head the task's join recorded (engine_transition.go's head block; LEGION,
// 2026-12-20 04:37:26Z). A implements; B, the task that merges, needs A, implements nothing, and its
// last step is the owner's acceptance. Every step up to the sign-off goes through the engine: A's
// implementation, B's start and join, whose end writes B's joined head and its input A
// (taskJoined), the step before B's acceptance, and the sign_off route's fact. The sign-off's pass
// writes one head, first as B's passed head (SetPassedHead), then as its joined head beside the
// inputs B's join wrote (SetJoinedHeads).
//
//   - The tester before the acceptance attests A at B's joined head, and names it; it does so also
//     where the engine merged B's base forward into B's own pull request after the join, and the
//     sign-off then passes the tester's commit, not the pull request's head.
//   - The planner names no commit, and the engine merged B's base forward into B's own pull request
//     after the join, so the pull request stands at another head than the joined one: the sign-off
//     passes the pull request's head.
//   - The reviewer approves B's pull request at that merged-forward head, the ancestry read of it
//     finding A there (seeded as the read's evidence): the sign-off passes the approved head, not
//     the joined one (S4OnMain's case). It does so also where the pull request moved on past the
//     approved head after the approval: the approval comes before the pull request's head.
//   - The planner names no commit and B has no pull request: a person merged A's pull request into
//     main before B's join, so B's branch holds nothing main lacks and the outbox opens none
//     (daemon/outbox_task_branch.go's openTaskPullRequest), which the deleted row stands for. No
//     step and no pull request names a head, and the sign-off passes B's joined head.
//
// In every case B keeps no joined inputs beside an empty joined head (ProgressJoinedHead.lean's
// InputsJ).
func TestTheOwnersSignOffOfATaskThatImplementsNothingFallsBackOnItsJoinedHead(t *testing.T) {
	t.Parallel()
	const forward = "head-b-forward"
	for _, tc := range []struct {
		name  string
		first claim.Role
		agent claim.Agent
		// pull is B's own pull request: "joined" at the head B's join read, "forward" moved to
		// forward by a merge of its base, "" none.
		pull string
		// named is the head the sign-off passes where that is not B's joined head; "" where it is,
		// named by the step (the tester's commit) or, with nothing named, as the last fallback.
		named string
		// later moves B's pull request on past the approved head after the approval.
		later bool
	}{
		{name: "the tester attests at the joined head", first: claim.RoleTester, agent: "tester-b", pull: "joined"},
		{name: "the tester attests at the joined head, B's own pull request merged forward", first: claim.RoleTester,
			agent: "tester-b", pull: "forward"},
		{name: "the planner names no commit, and B's own pull request names its merged-forward head", first: claim.RolePlanner,
			agent: "planner-b", pull: "forward", named: forward},
		{name: "the reviewer approves B's pull request at its merged-forward head", first: claim.RoleReviewer, agent: "reviewer-b",
			pull: "forward", named: forward},
		{name: "the reviewer approves B's pull request at its merged-forward head, and the pull request moves on", first: claim.RoleReviewer,
			agent: "reviewer-b", pull: "forward", named: forward, later: true},
		{name: "the planner names no commit, and B has no pull request", first: claim.RolePlanner, agent: "planner-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{string(tc.first), "acceptance:owner"}, agents: []claim.Agent{tc.agent, "owner"},
					needs: []string{"a"}, state: record.TaskWaiting})
			if tc.pull == "" {
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					return record.NewStore().DeletePullRequest(t.Context(), tx, f.pulls["b"].Repo, f.pulls["b"].Number)
				})
			}
			mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
			if tc.pull == "" {
				pullA := f.pulls["a"]
				mustTake(t, "a person's merge of A's pull request into main", applyFactsRaw(t, f.pool, f.engine)("merged-a", intake.PullRequestMerged{
					Repo: pullA.Repo, Number: pullA.Number, HeadSHA: "head-a", MergeSHA: "merge-a", Base: "main", MergedAt: stepClock.Add(time.Hour)}))
			}
			joinsEndAll(t, f.pool, f.engine)
			joined := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
			if joined.JoinedHead == "" || joined.JoinedHead == forward || joined.JoinedInputs["a"] != "head-a" {
				t.Fatalf("B's join wrote joined head %q and inputs %v; want a head other than %q, and A at head-a", joined.JoinedHead, joined.JoinedInputs, forward)
			}
			if tc.pull == "forward" {
				pull := pullRequestsOf(t, f.pool, f.issue.Key)[f.pulls["b"].Number]
				pull.HeadSHA = forward
				seedPR(t, f.pool, pull)
			}
			deliverStart(t, f.pool, f.issue.Key, "b", tc.first)
			done := completedBy(t, f.issue.Key, tc.first, tc.agent, "b", "")
			done.Commit, done.HandoffRecord = "", "b-"+string(tc.first)
			switch tc.first {
			case claim.RoleTester:
				done.Verdict, done.Commit = "pass", joined.JoinedHead
			case claim.RoleReviewer:
				done.Commit = joined.JoinedHead
			}
			done.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "b", tc.first).Entry.Entry
			mustTake(t, "B's "+string(tc.first)+" step", completeRaw(t, f.pool, f.engine, "b-"+string(tc.first), done))
			if tc.first == claim.RoleReviewer {
				approvedAt(t, f, "b", "a", forward)
			}
			if tc.later {
				pull := pullRequestsOf(t, f.pool, f.issue.Key)[f.pulls["b"].Number]
				pull.HeadSHA = "head-b-later"
				seedPR(t, f.pool, pull)
			}
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
			if before.State != record.TaskRunning || before.Place != stepPlace(2) || before.StepWait != record.StepWaitNone {
				t.Fatalf("B before the sign-off = state %s, place %+v, wait %q; want it running at its acceptance %+v",
					before.State, before.Place, before.StepWait, stepPlace(2))
			}
			by, generation, entry := treeArchitectsRead(t, f.pool, f.engine, f.issue.Key)
			result, err := factAnswered(t, f.pool, f.engine, "sign-off-b", intake.SignOff{Issue: f.issue.Key, By: by, Generation: generation, Entry: entry, Task: "b"})
			after := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
			t.Logf("the sign-off: error %v, refusal %+v; B before = passed head %q, joined head %q, inputs %v; after = state %s, place %+v, wait %q, passed head %q, joined head %q, inputs %v",
				err, result.Refusal, before.PassedHead, before.JoinedHead, before.JoinedInputs,
				after.State, after.Place, after.StepWait, after.PassedHead, after.JoinedHead, after.JoinedInputs)
			if len(after.JoinedInputs) > 0 && after.JoinedHead == "" {
				t.Fatalf("the sign-off left B, which implements nothing, with joined inputs %v and no joined head", after.JoinedInputs)
			}
			if err != nil || result.Refusal != nil {
				t.Fatalf("the owner's sign-off of B was not taken: error %v, refusal %+v", err, result.Refusal)
			}
			if after.State == record.TaskRunning && after.Place == stepPlace(2) && after.StepWait == record.StepWaitNone {
				t.Fatalf("the owner's sign-off of B left it running at its acceptance %+v with no wait", stepPlace(2))
			}
			want := tc.named
			if want == "" {
				want = joined.JoinedHead
			}
			if after.PassedHead != want || after.JoinedHead != want || after.JoinedInputs["a"] != "head-a" {
				t.Fatalf("the sign-off wrote B's passed head %q and joined head %q beside inputs %v; want %q for both (named %q, joined %q), beside A at head-a",
					after.PassedHead, after.JoinedHead, after.JoinedInputs, want, tc.named, joined.JoinedHead)
			}
		})
	}
}

// approvedAt approves task's review at head as the workflow core takes a reviewer's approval
// (INFRA-3570 S3: the engine's own round, approveAttestation and its TriggerReviewApproved move, is
// gone): the decision on the reviewer's row and the ancestry read of head finding input at its passed
// head (the read's evidence at this entry and join attempt) are seeded, and GitHub's clean read of
// task's pull request at head settles the round in the core, which attests the input and moves the
// task on.
func approvedAt(t *testing.T, f *attestationFixture, task, input, head string) {
	t.Helper()
	records := record.NewStore()
	onTask(t, f.pool, f.engine, f.issue.Key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		row, err := f.engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		row.Decision = &record.ReviewDecision{State: "approved", Head: head}
		if err := records.PutPhase(ctx, tx, row); err != nil {
			return err
		}
		run, err := f.engine.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		attester, _ := s.plan.TaskOf(task)
		read, _ := s.plan.TaskOf(input)
		return records.PutAttestation(ctx, tx, record.Attestation{Issue: s.issue.Key, Generation: s.issue.Generation, Task: input,
			Attester: task, Position: s.walk.Place.Position, Entry: run.Entry.Entry, Attempt: attester.JoinAttempt,
			SourceHead: read.PassedHead, ReadHead: head, Verdict: "read", Report: row.HandoffRecord})
	})
	pull := f.pulls[task]
	mustTake(t, "GitHub's clean read of "+task+"'s pull request at "+head, applyFactsRaw(t, f.pool, f.engine)("clean-"+task+"-"+head,
		intake.PullRequestMergeability{Repo: pull.Repo, Number: pull.Number, Base: pull.Base, HeadSHA: head,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReviewsRequested: new(0),
			HeadChecks: record.HeadChecksConcluded, ReadAt: f.engine.Now()}))
}
