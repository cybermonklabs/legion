package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func standsUntold(t *testing.T, pool *pgxpool.Pool, want phase.Phase, why string) {
	t.Helper()
	if got := issuePhase(t, pool); got != want {
		t.Fatalf("LEGION-208 is in %s, want %s: %s", got, want, why)
	}
	if told := reviewStuckNotices(t, pool); len(told) != 0 {
		t.Fatalf("the architect was told the round was stuck %+v, want nothing: %s", told, why)
	}
}

func TestAnApprovalOfABlockedHeadWhoseChecksConcludedMovesToAccepting(t *testing.T) {
	t.Parallel()
	for _, answer := range []struct {
		name       string
		state      record.MergeState
		mergeable  record.Mergeability
		requests   int
		headChecks record.HeadChecks
	}{
		{"clean", record.MergeStateClean, record.MergeabilityMergeable, 0, record.HeadChecksConcluded},
		{"draft", record.MergeStateDraft, record.MergeabilityMergeable, 0, record.HeadChecksConcluded},
		{"blocked with a code owner request", record.MergeStateBlocked, record.MergeabilityMergeable, 1, record.HeadChecksConcluded},
		{"blocked with checks running", record.MergeStateBlocked, record.MergeabilityMergeable, 0, record.HeadChecksRunning},
		{"unknown mergeability", record.MergeStateUnknown, record.MergeabilityUnknown, 0, record.HeadChecksUnread},
		{"conflicting", record.MergeStateDirty, record.MergeabilityConflicting, 0, record.HeadChecksConcluded},
	} {
		t.Run(answer.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, apply := uncheckedRound(t)
			reads := 0
			engine.cfg.ReadMergeState = func(PullRequestKey) { reads++ }
			apply("approve", approvalWaitingOnDispatch(headOne))
			apply("github-answer", intake.PullRequestMergeability{Repo: statesRepo, Number: 42, Base: "main", HeadSHA: headOne,
				Mergeable: answer.mergeable, MergeState: answer.state, ReviewsRequested: new(answer.requests), HeadChecks: answer.headChecks})
			apply("review-request-removed", intake.PullRequestReviewRequests{Repo: statesRepo, Number: 42, HeadSHA: headOne})
			standsUntold(t, pool, phase.Reviewing, "an approval still waits for Dispatch")
			if pr := recordedPR(t, pool, "LEGION-208"); pr.MergeState != answer.state || pr.Mergeability != answer.mergeable ||
				pr.ReviewsRequested == nil || *pr.ReviewsRequested != answer.requests || pr.HeadChecks != answer.headChecks {
				t.Fatalf("stored GitHub answer is %+v, want %+v retained for merge", pr, answer)
			}
			apply("dispatch-empty-set", heldAnswer(1001, "Sjawhar/Legion", headOne, "", dispatchVerdict{}))
			standsUntold(t, pool, phase.Accepting, "Dispatch published the empty set for the approved head")
			if reads != 0 {
				t.Fatalf("review asked GitHub for %d merge-state reads, want none", reads)
			}
		})
	}
}

type dispatchVerdict struct{ state, reason, ciCase string }

var (
	dispatchPassed  = dispatchVerdict{state: "yes", ciCase: "success"}
	dispatchPending = dispatchVerdict{state: "no", reason: "no_result", ciCase: "not_completed"}
	dispatchFailed  = dispatchVerdict{state: "no", reason: "fail", ciCase: "failure"}
)

func heldAnswer(seq int64, repo, head, check string, verdict dispatchVerdict, checks ...string) intake.DispatchCheckState {
	return intake.DispatchCheckState{Key: "LEGION-208", Mark: record.EventMark{Seq: seq, At: time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)},
		Repo: repo, Head: head, Checks: checks, Check: check, State: verdict.state, Reason: verdict.reason, CICase: verdict.ciCase,
		Roles: []string{"tester"}}
}

func approvalWaitingOnDispatch(head string) intake.PullRequestReview {
	return intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: head,
		HeadSHA: head, Author: testReviewApp, Body: "ship it", Submitted: submittedAt(reviewClaim, head, 1)}
}

func uncheckedRound(t *testing.T) (*pgxpool.Pool, *Engine, func(string, intake.Fact)) {
	t.Helper()
	pool := migratedPool(t)
	seedAt(t, pool, reviewRoot(), phase.Reviewing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne, Failing: []string{}, Cancelled: []string{}})
	if _, err := pool.Exec(t.Context(), "update pull_requests set mergeability = '', merge_state = '' where issue = 'LEGION-208'"); err != nil {
		t.Fatalf("leave GitHub's answer unread on the seeded pull request: %v", err)
	}
	seedRoundOneRows(t, pool)
	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.cfg.ReadMergeState = func(PullRequestKey) {}
	facts := applyFacts(t, pool, engine)
	if pr := recordedPR(t, pool, "LEGION-208"); len(pr.CheckRuns) != 0 || pr.CheckedHead != "" || pr.MergeState != record.MergeStateUnread {
		t.Fatalf("premise: the seeded pull request holds runs %+v checked at %q with merge state %q, want no run, no settlement and nothing read",
			pr.CheckRuns, pr.CheckedHead, pr.MergeState)
	}
	return pool, engine, func(id string, fact intake.Fact) {
		t.Helper()
		if result := facts(id, fact); result.Refusal != nil {
			t.Fatalf("%s was refused: %+v", id, result.Refusal)
		}
	}
}

func gitHubDeliveredNothing(t *testing.T, pool *pgxpool.Pool, why string) {
	t.Helper()
	if pr := recordedPR(t, pool, "LEGION-208"); len(pr.CheckRuns) != 0 || pr.CheckedHead != "" || pr.MergeState != record.MergeStateUnread {
		t.Fatalf("the pull request holds runs %+v checked at %q with merge state %q, want GitHub's record left as seeded: %s",
			pr.CheckRuns, pr.CheckedHead, pr.MergeState, why)
	}
}

func TestAnApprovalEndsItsRoundOnDispatchsHeldPassOfTheApprovedHead(t *testing.T) {
	t.Parallel()
	pool, engine, apply := uncheckedRound(t)
	reads := 0
	engine.cfg.ReadMergeState = func(PullRequestKey) { reads++ }
	apply("dispatch-event:LEGION-208:1001", heldAnswer(1001, "sjawhar/legion", headOne, "k1", dispatchPassed, "k1"))
	standsUntold(t, pool, phase.Reviewing, "premise: no review has approved the head Dispatch passed")

	apply("approve", approvalWaitingOnDispatch(headOne))
	standsUntold(t, pool, phase.Accepting, "the approval's head has Dispatch's pass of every check held")
	if reads != 0 {
		t.Fatalf("the round asked GitHub for %d merge-state reads, want none: Dispatch's held answer decides the review", reads)
	}
	gitHubDeliveredNothing(t, pool, "the round ended on Dispatch's answer with no check run and no merge state of GitHub's")
}

func completeApprovedReview(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	result := complete(t, pool, engine, "review-complete", reviewerCompletesAt(headOne))
	if result.Refusal != nil {
		t.Fatalf("the reviewer's completion = %+v, want it recorded", result.Refusal)
	}
	if row := reviewerRow(t, pool); !row.Completed() || row.HandoffCommit != headOne || row.HandoffRecord != "review-1" ||
		row.Decision == nil || row.Decision.State != "approved" || row.Decision.Head != headOne {
		t.Fatalf("the reviewer's row = %+v, want the completed handoff and standing approval of %s", row, headOne)
	}
}

func TestAnApprovalWaitsOnDispatchsPendingCheckAndEndsOnItsNextState(t *testing.T) {
	t.Parallel()
	pool, engine, apply := uncheckedRound(t)
	apply("approve", approvalWaitingOnDispatch(headOne))
	completeApprovedReview(t, pool, engine)
	standsUntold(t, pool, phase.Reviewing, "the review is complete and Dispatch holds no answer for the approved head")

	apply("dispatch-event:LEGION-208:1001", heldAnswer(1001, "sjawhar/legion", headEarlier, "k1", dispatchPassed, "k1"))
	standsUntold(t, pool, phase.Reviewing, "Dispatch's pass is of a head the pull request does not stand at")
	apply("dispatch-event:LEGION-208:1002", heldAnswer(1002, "sjawhar/widgets", headOne, "k1", dispatchPassed, "k1"))
	standsUntold(t, pool, phase.Reviewing, "Dispatch's pass is of the same commit in a repository the pull request is not in")

	apply("dispatch-event:LEGION-208:1003", heldAnswer(1003, "sjawhar/legion", headOne, "k1", dispatchPassed, "k1", "k2"))
	standsUntold(t, pool, phase.Reviewing, "Dispatch holds a pass of k1 and no state of k2, a check of the head's set")
	apply("dispatch-event:LEGION-208:1004", heldAnswer(1004, "sjawhar/legion", headOne, "k2", dispatchPending, "k1", "k2"))
	standsUntold(t, pool, phase.Reviewing, "Dispatch holds k2 with no result yet")

	apply("dispatch-event:LEGION-208:1005", heldAnswer(1005, "sjawhar/legion", headOne, "k2", dispatchPassed, "k1", "k2"))
	standsUntold(t, pool, phase.Accepting, "Dispatch's next state of the pending check is a pass, and every check of the approved head passed")
	gitHubDeliveredNothing(t, pool, "the completed review ended even though the GitHub settlement never arrived")
}

func TestAnApprovalEndsItsRoundOnDispatchsConcludedFailureAndTheFailureIsTold(t *testing.T) {
	t.Parallel()
	pool, _, apply := uncheckedRound(t)
	apply("approve", approvalWaitingOnDispatch(headOne))
	apply("dispatch-event:LEGION-208:1001", heldAnswer(1001, "sjawhar/legion", headOne, "k1", dispatchPassed, "k1", "k2"))
	standsUntold(t, pool, phase.Reviewing, "Dispatch holds no state of k2, a check of the head's set")

	apply("dispatch-event:LEGION-208:1002", heldAnswer(1002, "sjawhar/legion", headOne, "k2", dispatchFailed, "k1", "k2"))
	standsUntold(t, pool, phase.Accepting, "every check of the approved head concluded, k2 failed: a concluded failure ends an approved round as a failed check run does")
	if held, _ := heldStates(t, pool, "LEGION-208", headOne, ""); held.States["k2"].State != "no" || held.States["k2"].Reason != "fail" {
		t.Fatalf("after the round ended the record holds k2 as %+v, want Dispatch's failure kept", held.States["k2"])
	}
	told := ciSettledMessages(t, pool, headOne)
	if len(told) == 0 {
		t.Fatalf("role messages %+v, want the settled answer with its failed check told", roleMessagesOf(t, pool, "LEGION-208"))
	}
	for _, message := range told {
		if !strings.Contains(message.Body, "k2") {
			t.Fatalf("the settled answer was told to %s as %q, want it to name k2, the check that failed", message.Role, message.Body)
		}
	}
	toldOncePerRole(t, told, "Dispatch settled one answer for the head")
}

func TestABootEndsAWaitingApprovalsRoundOnDispatchStatesAlreadyHeld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, head string
		want       phase.Phase
		why        string
	}{
		{"a held pass of the approved head", headOne, phase.Accepting, "the boot finds a pass of every check of the approved head held"},
		{"a held pass of a head the pull request does not stand at", headEarlier, phase.Reviewing, "the held pass is of another head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, apply := uncheckedRound(t)
			apply("approve", approvalWaitingOnDispatch(headOne))
			completeApprovedReview(t, pool, engine)
			standsUntold(t, pool, phase.Reviewing, "premise: Dispatch holds no answer for the approved head")
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				if _, err := records.PutCheckSet(t.Context(), tx, "LEGION-208", "sjawhar/legion", tc.head, []string{"k1"}, 1001); err != nil {
					return err
				}
				_, err := records.PutCheckState(t.Context(), tx, record.HeldCheckState{Issue: "LEGION-208", Repo: "sjawhar/legion", Head: tc.head,
					Check: "k1", State: dispatchPassed.state, CICase: dispatchPassed.ciCase, Roles: []string{"tester"}, Seq: 1001})
				return err
			})
			standsUntold(t, pool, phase.Reviewing, "premise: states an earlier release held move nothing before the boot")

			apply("boot:LEGION:1", intake.DaemonBooted{Boot: 1})
			standsUntold(t, pool, tc.want, tc.why)
			gitHubDeliveredNothing(t, pool, "the boot read no GitHub answer")
		})
	}
}

func TestAnApprovedJoinInputEndsItsRoundOnDispatchsPassWhileGitHubHoldsACodeOwnerReviewOpen(t *testing.T) {
	t.Parallel()
	const repo, branch, join = "sjawhar/legion", "legion/LEGION-208.b", "legion/LEGION-208.b.join"
	pool := migratedPool(t)
	engine := returnEngine()
	engine.cfg.ReadMergeState = func(PullRequestKey) {}
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskDone},
		planTask{id: "b", steps: []string{"implementer", "reviewer", "tester"}, agents: []claim.Agent{"implementer-2", "reviewer-2", "tester-2"},
			needs: []string{"a", "c"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-4"}, needs: []string{"b"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "a", "legion/LEGION-208.a")
	seedTaskBranch(t, pool, root.Key, "c", "legion/LEGION-208.c")
	seedTaskBranch(t, pool, root.Key, "b", branch)
	seedTaskBranch(t, pool, root.Key, "z", claim.IssueBranch(root.Key))
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: 45, Branch: branch, Base: join,
		HeadSHA: headOne, Failing: []string{}, Cancelled: []string{}, CheckRuns: []record.AttemptRun{},
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked})
	reviewer := agentClaim(t, root.Key, "reviewer-2")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: reviewer, StepTask: "b", StepPlace: 2,
		Decision: &record.ReviewDecision{State: "approved", Head: headOne}, HandoffRecord: "review-b", HandoffVersion: 1, Summary: "reviewed"})
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2}, reviewer,
		record.RunEntry{Entry: 1, Task: "Continue root. Issue: LEGION-208. Task: b. Phase: reviewing. Pull request: #45."}, stepClock, true)
	seedClaimSession(t, pool, reviewer, "ses-reviewer-2")
	facts := applyFacts(t, pool, engine)
	apply := func(id string, fact intake.Fact) {
		t.Helper()
		if result := facts(id, fact); result.Refusal != nil {
			t.Fatalf("%s was refused: %+v", id, result.Refusal)
		}
	}
	atReview := func(why string) {
		t.Helper()
		if got := tasksOf(t, pool, engine, root.Key)["b"]; got.State != record.TaskRunning || got.Place != stepPlace(2) {
			t.Fatalf("task b is %s at %+v, want it running at its review: %s", got.State, got.Place, why)
		}
	}

	apply("settled-45", intake.PullRequestChecks{Repo: repo, Number: 45, HeadSHA: headOne, Generation: 1, Snapshot: headOne + "-1",
		CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}}, Failing: []string{}, Cancelled: []string{}})
	codeOwner := 1
	apply("read-45", intake.PullRequestMergeability{Repo: repo, Number: 45, Base: join, HeadSHA: headOne, Mergeable: record.MergeabilityMergeable,
		MergeState: record.MergeStateBlocked, ReviewsRequested: &codeOwner, HeadChecks: record.HeadChecksConcluded,
		ReadAt: time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)})
	pr := storedPullRequest(t, pool, repo, 45)
	if pr == nil || pr.MergeState != record.MergeStateBlocked || pr.ReviewsRequested == nil || *pr.ReviewsRequested != 1 ||
		!classify.ChecksConcludedOnHead(*pr) || len(pr.Failing) != 0 {
		t.Fatalf("premise: #45 after GitHub's settlement and answer = %+v, want blocked, one review asked for and every run of its head green", pr)
	}
	atReview("Dispatch holds no answer for #45's head")

	apply("dispatch-event:LEGION-208:1001", heldAnswer(1001, repo, headEarlier, "k1", dispatchPassed, "k1"))
	atReview("Dispatch's pass is of a head #45 does not stand at")

	apply("dispatch-event:LEGION-208:1002", heldAnswer(1002, repo, headOne, "k1", dispatchPassed, "k1"))
	if got := tasksOf(t, pool, engine, root.Key)["b"]; got.State != record.TaskRunning || got.Place.Kind != record.PlaceStep || got.Place.Position <= 2 {
		t.Fatalf("task b is %s at %+v, want it running past its review: the approval of #45's head stands and Dispatch holds its pass, whatever GitHub says of merging #45",
			got.State, got.Place)
	}
	if after := storedPullRequest(t, pool, repo, 45); after == nil || after.State != record.PullRequestOpen {
		t.Fatalf("#45 after the round ended = %+v, want it still open: an input of z merges with z's join, never on its own", after)
	}
}
