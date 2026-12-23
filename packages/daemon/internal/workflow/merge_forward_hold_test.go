package workflow

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func heldIn(role claim.Role, at phase.Phase, why record.ConflictWhy) record.MergeForwardMessage {
	return record.MergeForwardMessage{Role: role, Step: record.MergeForwardHold, Head: conflictHead, Base: "main", Phase: at,
		Repo: "sjawhar/legion", PullRequest: 42, Why: why}
}

func withdrawnIn(at phase.Phase, why record.ConflictWhy) record.MergeForwardMessage {
	return record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardWithdrawn, Head: conflictHead, Base: "main",
		Phase: at, Repo: "sjawhar/legion", PullRequest: 42, Why: why}
}

func queuedWithdrawalLeft(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) string {
	t.Helper()
	var left string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		_, _, left, err = MergeForwardAt(t.Context(), record.NewStore(), tx, key, record.MergeForwardMessage{Role: role, Step: record.MergeForwardWithdrawn,
			Head: conflictHead, Repo: "sjawhar/legion", PullRequest: 42})
		return err
	})
	return left
}

func mergerAsked() record.MergeForwardMessage {
	return record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardAsk, Head: conflictHead, Base: "main",
		Phase: phase.Merging, Repo: "sjawhar/legion", PullRequest: 42, Why: record.ConflictMergeNext}
}

func approvesConflictHead(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	approvesAsTheReviewer(t, pool, readsAfter(-time.Minute), 1, conflictHead, firstConflictRead.Add(-time.Minute))
}

func waitingOnTheMergeState() record.PullRequest {
	pr := settledGreen("ci")
	pr.MergeState = record.MergeStateUnknown
	return pr
}

var requiresCurrent = &record.BaseRules{Required: []string{"ci"}, Strict: true}

func TestATesterStartedAfterTheReviewWithdrawsTheImplementersAsk(t *testing.T) {
	t.Parallel()
	pool := plannedConflictIssue(t, phase.Reviewing, waitingOnTheMergeState(), "implementer", "reviewer", "tester")
	approvesConflictHead(t, pool)
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the approval the issue is in %s, want reviewing: the approval waits on GitHub's merge state", got)
	}
	why := record.ConflictRequiresCurrent
	applyRefusingNothing(t, pool, readsAfter(0), conflictingRead(requiresCurrent))
	legacyRoundAsk(t, pool, 0, why)
	applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait), conflictingRead(requiresCurrent))
	if got := issuePhase(t, pool); got != phase.Testing {
		t.Fatalf("after the confirmed conflict the issue is in %s, want testing: the approval of a conflicting head ends its round", got)
	}
	want := []record.MergeForwardMessage{implementerAsked(phase.Reviewing, why), heldIn(claim.RoleReviewer, phase.Reviewing, why),
		withdrawnIn(phase.Testing, why)}
	asked := mergeForwardMessages(t, pool)
	if !reflect.DeepEqual(asked, want) {
		t.Errorf("the merge-forward messages are %+v, want %+v: the tester's round withdraws the ask and holds nobody", asked, want)
	}
	issue := storedIssue(t, pool, "LEGION-208")
	if worker, held := heldWorker(issue, nil, recordedPR(t, pool, "LEGION-208"), record.StandsAt(issue)); held {
		t.Errorf("the fence's held rule names the %s, want nobody: the ask is withdrawn", worker)
	}

	landsMergeForward(t, pool)
	if got := mergeForwardMessages(t, pool)[len(asked):]; len(got) != 0 {
		t.Errorf("the landing in testing queued %v, want no landing message or new review", toldWho(got))
	}
	result := complete(t, pool, readsAfter(4*time.Minute), "the tester's pass at the replaced head", intake.HandoffComplete{Generation: 1,
		Issue: "LEGION-208", Role: claim.RoleTester, Claim: claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleTester)), Summary: "tested", Verdict: "pass", Commit: conflictHead,
		HandoffRecord: "test-1", HandoffVersion: 1})
	if code := refusalCode(result); code != "HANDOFF_HEAD_MERGED_FORWARD" {
		t.Errorf("the tester's pass at %s, the head the merge replaced, was answered %q, want HANDOFF_HEAD_MERGED_FORWARD", conflictHead, code)
	}
	if got := issuePhase(t, pool); got != phase.Testing {
		t.Errorf("after the tester's completion at the replaced head the issue is in %s, want testing", got)
	}
}

func TestATesterStartedByTheSignOffWithdrawsTheImplementersAsk(t *testing.T) {
	t.Parallel()
	pool := plannedConflictIssue(t, phase.Accepting, settledGreen("lint"), "implementer", "acceptance:owner", "tester")
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	engine := readsAfter(2 * time.Minute)
	applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, "LEGION-208"))
	if got := issuePhase(t, pool); got != phase.Testing {
		t.Fatalf("after the owner's sign-off the issue is in %s, want testing", got)
	}
	why := record.ConflictCheckNotGreen
	want := []record.MergeForwardMessage{withChecks(implementerAsked(phase.Accepting, why), "ci"), withdrawnIn(phase.Testing, why)}
	asked := mergeForwardMessages(t, pool)
	if !reflect.DeepEqual(asked, want) {
		t.Errorf("the merge-forward messages are %+v, want %+v: the tester's round withdraws the ask and holds nobody", asked, want)
	}
	if mf := recordedPR(t, pool, "LEGION-208").MergeForward; mf == nil || mf.Phase != phase.Accepting || !mf.Withdrawn {
		t.Errorf("the record's merge forward = %+v, want the implementer's ask made in accepting, kept and marked withdrawn", mf)
	}
	landsMergeForward(t, pool)
	if got := toldWho(mergeForwardMessages(t, pool)[len(asked):]); len(got) != 0 {
		t.Errorf("the landing in testing queued %v, want nothing: no ask holds the tester", got)
	}
}

func TestAWithdrawalEndsOnceItsRoleStandsAtTheImplementationStepThatDroppedTheAsk(t *testing.T) {
	t.Parallel()
	pool := plannedConflictIssue(t, phase.Accepting, settledGreen("lint"), "implementer", "acceptance:owner", "tester")
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	engine := readsAfter(2 * time.Minute)
	applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, "LEGION-208"))
	why := record.ConflictCheckNotGreen
	want := []record.MergeForwardMessage{withChecks(implementerAsked(phase.Accepting, why), "ci"), withdrawnIn(phase.Testing, why)}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("the merge-forward messages are %+v, want %+v: the move into testing withdraws the ask", got, want)
	}
	if left := queuedWithdrawalLeft(t, pool, "LEGION-208", claim.RoleImplementer); left != "" {
		t.Fatalf("the implementer's withdrawal in testing ends undelivered (%s), want it delivered", left)
	}

	applyRefusingNothing(t, pool, readsAfter(4*time.Minute), intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleTester, Claim: seededClaim(t, claim.RoleTester), Summary: "tested", Verdict: "fail", Commit: conflictHead,
		HandoffRecord: "test-1", HandoffVersion: 1})
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("after the tester's fail the issue is in %s, want implementing", got)
	}
	if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked != nil {
		t.Fatalf("the record's merge forward = %+v, want none: the move into implementing drops it", asked)
	}
	if left := queuedWithdrawalLeft(t, pool, "LEGION-208", claim.RoleImplementer); left == "" {
		t.Errorf("the implementer's withdrawal is delivered at its own implementation step, want it ended undelivered: the merge is its own work there")
	}
}

func TestAPlannerAfterTheImplementerIsHeldAndFenced(t *testing.T) {
	t.Parallel()
	pool := plannedConflictIssue(t, phase.Implementing, settledGreen("lint"), "implementer", "planner", "tester")
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	completesImplementingAt(t, pool)
	if got := issuePhase(t, pool); got != phase.Planning {
		t.Fatalf("after the implementer's completion the issue is in %s, want planning", got)
	}
	unread := record.ConflictRulesUnread
	want := []record.MergeForwardMessage{withChecks(implementerAsked(phase.Implementing, record.ConflictCheckNotGreen), "ci"),
		implementerAsked(phase.Planning, unread), heldIn(claim.RolePlanner, phase.Planning, unread)}
	asked := mergeForwardMessages(t, pool)
	if !reflect.DeepEqual(asked, want) {
		t.Errorf("the merge-forward messages are %+v, want %+v: the planner works in the workspace the implementer merges in", asked, want)
	}

	landsMergeForward(t, pool)
	if got := toldWho(mergeForwardMessages(t, pool)[len(asked):]); !reflect.DeepEqual(got, []string{"planner landed"}) {
		t.Errorf("the landing in planning queued %v, want the planner told the new head", got)
	}
	planned := func(commit string) intake.HandoffComplete {
		return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RolePlanner, Claim: claim.Token(treeRoleToken(t, "LEGION-208", claim.RolePlanner)), Summary: "planned",
			Commit: commit, HandoffRecord: "plan-" + commit, HandoffVersion: 1}
	}
	result := complete(t, pool, readsAfter(4*time.Minute), "the planner at the replaced head", planned(conflictHead))
	if code := refusalCode(result); code != "HANDOFF_HEAD_MERGED_FORWARD" {
		t.Fatalf("the planner's completion at %s, the head the merge replaced, was answered %q, want HANDOFF_HEAD_MERGED_FORWARD", conflictHead, code)
	}
	if got := issuePhase(t, pool); got != phase.Planning {
		t.Fatalf("after the planner's completion at the replaced head the issue is in %s, want planning", got)
	}
	applyRefusingNothing(t, pool, readsAfter(5*time.Minute), planned(forwardHead))
	if got := issuePhase(t, pool); got != phase.Testing {
		t.Fatalf("after the planner's completion at %s, the head the merge left, the issue is in %s, want testing", forwardHead, got)
	}
}

func TestADefaultStepThatStartsWhileTheMergeIsOpenIsHeldOnlyOutsideARound(t *testing.T) {
	t.Parallel()
	why := record.ConflictRequiresCurrent
	for _, tc := range []struct {
		name    string
		from    phase.Phase
		start   intake.Fact
		to      phase.Phase
		started record.MergeForwardMessage
	}{
		{name: "the move into reviewing after the tester's completion withdraws the ask", from: phase.Testing,
			start: intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleTester)),
				Summary: "tested", Verdict: "pass", Commit: conflictHead, HandoffRecord: "test-1", HandoffVersion: 1},
			to: phase.Reviewing, started: withdrawnIn(phase.Reviewing, why)},
		{name: "the reviewer's move back into testing withdraws the ask", from: phase.Reviewing,
			start: intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleReviewer, To: phase.Testing, Reason: "the work needs another look"},
			to:    phase.Testing, started: withdrawnIn(phase.Testing, why)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := seedConflictIssue(t, tc.from, PhaseStatus(tc.from), settledGreen("lint"))
			confirmsConflict(t, pool, requiresCurrent)
			legacyRoundAsk(t, pool, conflictConfirmWait, why)
			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), tc.start)
			if got := issuePhase(t, pool); got != tc.to {
				t.Fatalf("after the start the issue is in %s, want %s", got, tc.to)
			}
			want := []record.MergeForwardMessage{implementerAsked(tc.from, why), heldIn(recordtest.LineRole(tc.from), tc.from, why), tc.started}
			if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
				t.Errorf("the merge-forward messages are %+v, want %+v", got, want)
			}
		})
	}
}

func TestAWorkerStartedAgainWhileTheMergeIsOpenIsHeld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fresh bool
	}{
		{name: "resumed session"},
		{name: "fresh session", fresh: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-208"
			const why = record.ConflictRequiresCurrent
			pool := seedConflictIssue(t, phase.Testing, "testing", settledGreen("lint"))
			confirmsConflict(t, pool, requiresCurrent)
			legacyRoundAsk(t, pool, conflictConfirmWait, why)
			run := entryOf(t, pool, key, claim.RoleTester)
			if run.Claim == "" || run.Entry.Entry == 0 {
				t.Fatalf("no current tester entry to retry: %+v", run)
			}
			applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.RestartPhase{
				Issue: key, Role: claim.RoleTester, Claim: run.Claim, FreshSession: tc.fresh,
			})
			if got := issuePhase(t, pool); got != phase.Testing {
				t.Fatalf("after the retry the issue is in %s, want testing", got)
			}
			if starts := roleStartsOf(t, pool, key, claim.RoleTester); len(starts) != 1 ||
				starts[0].Entry != run.Entry.Entry || !starts[0].ResendEntry || starts[0].FreshSession != tc.fresh {
				t.Fatalf("the tester has starts %+v, want one retry of entry %d, fresh session %t", starts, run.Entry.Entry, tc.fresh)
			}
			want := []record.MergeForwardMessage{implementerAsked(phase.Testing, why), heldIn(claim.RoleTester, phase.Testing, why),
				heldIn(claim.RoleTester, phase.Testing, why)}
			if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
				t.Errorf("after the retry the merge-forward messages are %+v, want %+v: the tester starts again while the implementer merges", got, want)
			}
		})
	}
}

func TestAWorkerRelaunchedWhileTheMergeIsOpenIsHeldAtItsReady(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		landed bool
		ready  claim.Role
		want   []string
	}{
		{name: "the tester's relaunch is held", ready: claim.RoleTester, want: []string{"tester hold"}},
		{name: "control: the asked implementer's relaunch holds nobody", ready: claim.RoleImplementer},
		{name: "control: a relaunch once the merge landed holds nobody", landed: true, ready: claim.RoleTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := testerHeldWhileTheImplementerMerges(t)
			if tc.landed {
				landsMergeForward(t, pool)
			}
			before := len(mergeForwardMessages(t, pool))
			applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.ClaimReady{Issue: "LEGION-208", Role: tc.ready, Launch: 2})
			var held []string
			for _, message := range mergeForwardMessages(t, pool)[before:] {
				if message.Step == record.MergeForwardHold {
					held = append(held, string(message.Role)+" "+string(message.Step))
				}
			}
			if !reflect.DeepEqual(held, tc.want) {
				t.Errorf("the ready of the %s's launch 2 queued the holds %v, want %v", tc.ready, held, tc.want)
			}
		})
	}
}

func testerHeldWhileTheImplementerMerges(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testerHeldOn(t, seedConflictIssue(t, phase.Testing, "testing", settledGreen("lint")))
}

func testerHeldOn(t *testing.T, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	why := record.ConflictRequiresCurrent
	confirmsConflict(t, pool, requiresCurrent)
	legacyRoundAsk(t, pool, conflictConfirmWait, why)
	if got, want := mergeForwardMessages(t, pool), []record.MergeForwardMessage{implementerAsked(phase.Testing, why),
		heldIn(claim.RoleTester, phase.Testing, why)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the confirmed conflict the merge-forward messages are %+v, want %+v", got, want)
	}
	return pool
}

func TestAWorkerSentItsWorkAgainWhileTheMergeIsOpenIsHeld(t *testing.T) {
	t.Parallel()
	why := record.ConflictRequiresCurrent
	for _, tc := range []struct {
		name string
		send func(ctx context.Context, tx pgx.Tx, e *Engine, s TaskScope, entry record.Run) error
	}{
		{name: "the silence repair", send: func(ctx context.Context, tx pgx.Tx, e *Engine, s TaskScope, entry record.Run) error {
			return e.repairSilence(ctx, tx, s, s.issue, record.RoleRun{Claim: &record.RoleClaim{GivenEntry: entry.Entry.Entry}}, entry,
				intake.WorkerSilent{Issue: "LEGION-208", Role: claim.RoleTester, Generation: 1, LastStep: e.now().Add(-2 * time.Hour), Bound: time.Hour},
				e.now())
		}},
		{name: "admission's send of an owed entry", send: func(ctx context.Context, tx pgx.Tx, e *Engine, s TaskScope, entry record.Run) error {
			return e.SendOwedEntry(ctx, tx, s, claim.RoleTester, entry)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := testerHeldWhileTheImplementerMerges(t)
			engine := readsAfter(3 * time.Minute)
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, "LEGION-208")
				if err != nil {
					return err
				}
				s, err := engine.PromotedScope(ctx, tx, *issue, claim.RoleTester)
				if err != nil {
					return err
				}
				entry, err := engine.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleTester)
				if err != nil {
					return err
				}
				return tc.send(ctx, tx, engine, s, entry)
			})
			want := []record.MergeForwardMessage{implementerAsked(phase.Testing, why), heldIn(claim.RoleTester, phase.Testing, why),
				heldIn(claim.RoleTester, phase.Testing, why)}
			if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
				t.Errorf("after %s the merge-forward messages are %+v, want %+v: the tester is sent work while the implementer merges", tc.name, got, want)
			}
		})
	}
}

func TestAPlannerHeldAtItsStartIsRefusedAtTheReplacedHead(t *testing.T) {
	t.Parallel()
	pool := plannerStartedWhileTheSecondMergeIsAsked(t)
	result := complete(t, pool, readsAfter(7*time.Minute), "the planner at the first replaced head", intake.HandoffComplete{Generation: 1,
		Issue: "LEGION-208", Role: claim.RolePlanner, Claim: claim.Token(treeRoleToken(t, "LEGION-208", claim.RolePlanner)), Summary: "planned", Commit: conflictHead,
		HandoffRecord: "plan-1", HandoffVersion: 1})
	if code := refusalCode(result); code != "HANDOFF_HEAD_MERGED_FORWARD" {
		t.Fatalf("the planner's completion at %s was answered %q (%+v), want HANDOFF_HEAD_MERGED_FORWARD", conflictHead, code, result.Refusal)
	}
}

func plannerStartedWhileTheSecondMergeIsAsked(t *testing.T) *pgxpool.Pool {
	t.Helper()
	requiresCI := &record.BaseRules{Required: []string{"ci"}}
	why := record.ConflictCheckNotGreen
	pool := plannedConflictIssue(t, phase.Reviewing, settledGreen("lint"), "implementer", "reviewer", "planner")
	confirmsConflict(t, pool, requiresCI)
	legacyRoundAsk(t, pool, conflictConfirmWait, why)
	landsMergeForward(t, pool)
	again := conflictingRead(requiresCI)
	again.HeadSHA = forwardHead
	applyRefusingNothing(t, pool, readsAfter(4*time.Minute), again)
	applyRefusingNothing(t, pool, readsAfter(5*time.Minute), again)
	legacyRoundAsk(t, pool, 5*time.Minute, why)
	approvesAsTheReviewer(t, pool, readsAfter(6*time.Minute), 2, forwardHead, firstConflictRead.Add(6*time.Minute))
	if got := issuePhase(t, pool); got != phase.Planning {
		t.Fatalf("after the approval of %s the issue is in %s, want planning", forwardHead, got)
	}
	if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked == nil || asked.Head != forwardHead || asked.Landed != "" || asked.Phase != phase.Reviewing {
		t.Fatalf("the record's merge forward = %+v, want the second ask, of %s in reviewing, not landed", asked, forwardHead)
	}
	return pool
}

func TestARefusalOnAClosedPullRequestTellsNoWorkerToWait(t *testing.T) {
	t.Parallel()
	pool := plannerStartedWhileTheSecondMergeIsAsked(t)
	applyRefusingNothing(t, pool, readsAfter(8*time.Minute), closedAt(forwardHead, firstConflictRead.Add(8*time.Minute)))
	issue, pr := storedIssue(t, pool, "LEGION-208"), recordedPR(t, pool, "LEGION-208")
	if pr.State != record.PullRequestClosed || pr.MergeForward == nil || pr.MergeForward.Head != forwardHead || issue.Phase != phase.Planning {
		t.Fatalf("after the close the pull request is %s with the ask %+v and the issue in %s, want it closed with the second ask kept, in planning",
			pr.State, pr.MergeForward, issue.Phase)
	}
	if worker, held := heldWorker(issue, nil, pr, record.StandsAt(issue)); held {
		t.Errorf("on the closed pull request the held rule names the %s, want nobody: no landing can come", worker)
	}
}

func TestTheDefaultStepsSendWhatTheySentWhenAReviewedHeadConflicts(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", waitingOnTheMergeState())
	approvesConflictHead(t, pool)
	why := record.ConflictRequiresCurrent
	applyRefusingNothing(t, pool, readsAfter(0), conflictingRead(requiresCurrent))
	legacyRoundAsk(t, pool, 0, why)
	applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait), conflictingRead(requiresCurrent))
	want := []record.MergeForwardMessage{implementerAsked(phase.Reviewing, why), heldIn(claim.RoleReviewer, phase.Reviewing, why)}
	sent := func(after string, at phase.Phase) {
		t.Helper()
		if got := issuePhase(t, pool); got != at {
			t.Fatalf("after %s the issue is in %s, want %s", after, got, at)
		}
		if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
			t.Fatalf("after %s the merge-forward messages are %+v, want %+v", after, got, want)
		}
		if told := noticeCount(t, pool, "checks-red"); told != 1 {
			t.Fatalf("after %s the architect has %d checks-red notices, want 1", after, told)
		}
		if moves := backwardMoves(t, pool); len(moves) != 0 {
			t.Fatalf("after %s the moves back counted are %v, want none", after, moves)
		}
	}
	sent("the confirmed conflict", phase.Accepting)

	engine := readsAfter(2 * time.Minute)
	applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, "LEGION-208"))
	sent("the sign-off", phase.Retro)

	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleImplementer, Claim: claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleImplementer)), Summary: "retro done", Commit: conflictHead})
	want = append(want, heldIn(claim.RoleMerger, phase.Merging, why))
	sent("the retro's completion", phase.Merging)

	applyRefusingNothing(t, pool, readsAfter(3*time.Minute+30*time.Second), intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleMerger, Launch: 2})
	if got, held := mergeForwardMessages(t, pool), append(slices.Clone(want), heldIn(claim.RoleMerger, phase.Merging, why)); !reflect.DeepEqual(got, held) {
		t.Errorf("after the ready of the merger's launch 2 the merge-forward messages are %+v, want %+v: the ready holds the merger again", got, held)
	}
	if told := noticeCount(t, pool, "checks-red"); told != 1 {
		t.Errorf("after the ready of the merger's launch 2 the architect has %d checks-red notices, want 1", told)
	}
	if moves := backwardMoves(t, pool); len(moves) != 0 {
		t.Errorf("after the ready of the merger's launch 2 the moves back counted are %v, want none", moves)
	}

	asked := len(mergeForwardMessages(t, pool))
	applyRefusingNothing(t, pool, readsAfter(4*time.Minute), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead, Sender: "legion-implementer[bot]"})
	if got := toldWho(mergeForwardMessages(t, pool)[asked:]); !reflect.DeepEqual(got, []string{"merger landed"}) {
		t.Fatalf("the landing in merging queued %v, want the merger told and the reviewer asked for no new review", got)
	}
}

func TestAMergeForwardTellsTheWorkerOfThePhaseInEveryOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		steps  []string
		at     phase.Phase
		pr     record.PullRequest
		ask    []string
		land   []string
		legacy bool
	}{
		{name: "the default steps, implementing", at: phase.Implementing, pr: settledGreen("lint"),
			ask: []string{"implementer ask"}, land: []string{}},
		{name: "the default steps, testing", at: phase.Testing, pr: settledGreen("lint"),
			ask: []string{"implementer ask", "tester hold"}, land: []string{"tester landed"}, legacy: true},
		{name: "the default steps, reviewing", at: phase.Reviewing, pr: settledGreen("lint"),
			ask: []string{"implementer ask", "reviewer hold"}, land: []string{"reviewer landed"}, legacy: true},
		{name: "the default steps, accepting", at: phase.Accepting, pr: askedInReviewing(),
			ask: []string{}, land: []string{}},
		{name: "the default steps, retro", at: phase.Retro, pr: askedInReviewing(),
			ask: []string{}, land: []string{}},
		{name: "the default steps, merging", at: phase.Merging, pr: settledGreen("lint"),
			ask: []string{"merger ask"}, land: []string{"merger landed"}},
		{name: "implementer reviewer tester, testing", steps: []string{"implementer", "reviewer", "tester"}, at: phase.Testing, pr: settledGreen("lint"),
			ask: []string{"implementer ask", "tester hold"}, land: []string{"tester landed"}, legacy: true},
		{name: "implementer reviewer tester, reviewing", steps: []string{"implementer", "reviewer", "tester"}, at: phase.Reviewing, pr: settledGreen("lint"),
			ask: []string{"implementer ask", "reviewer hold"}, land: []string{"reviewer landed"}, legacy: true},
		{name: "implementer acceptance:owner reviewer, accepting", steps: []string{"implementer", "acceptance:owner", "reviewer"}, at: phase.Accepting, pr: settledGreen("lint"),
			ask: []string{"implementer ask"}, land: []string{}},
		{name: "implementer acceptance:owner reviewer, reviewing", steps: []string{"implementer", "acceptance:owner", "reviewer"}, at: phase.Reviewing, pr: settledGreen("lint"),
			ask: []string{"implementer ask", "reviewer hold"}, land: []string{"reviewer landed"}, legacy: true},
		{name: "implementer planner reviewer, planning", steps: []string{"implementer", "planner", "reviewer"}, at: phase.Planning, pr: settledGreen("lint"),
			ask: []string{"implementer ask", "planner hold"}, land: []string{"planner landed"}},
		{name: "implementer reviewer planner, planning", steps: []string{"implementer", "reviewer", "planner"}, at: phase.Planning, pr: settledGreen("lint"),
			ask: []string{"implementer ask", "planner hold"}, land: []string{"planner landed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pool *pgxpool.Pool
			if len(tc.steps) == 0 {
				pool = seedConflictIssue(t, tc.at, PhaseStatus(tc.at), tc.pr)
			} else {
				pool = plannedConflictIssue(t, tc.at, tc.pr, tc.steps...)
			}
			confirmsConflict(t, pool, requiresCurrent)
			if tc.legacy {
				if got := toldWho(mergeForwardMessages(t, pool)); len(got) != 0 {
					t.Errorf("the confirmed conflict in %s queued %v, want nothing: no conflict interrupts the round", tc.at, got)
				}
				legacyRoundAsk(t, pool, conflictConfirmWait, record.ConflictRequiresCurrent)
			}
			asked := mergeForwardMessages(t, pool)
			if got := toldWho(asked); !reflect.DeepEqual(got, tc.ask) {
				t.Errorf("the confirmed conflict in %s queued %v, want %v", tc.at, got, tc.ask)
			}
			landsMergeForward(t, pool)
			landed := mergeForwardMessages(t, pool)[len(asked):]
			if got := toldWho(landed); !reflect.DeepEqual(got, tc.land) {
				t.Errorf("the landing in %s queued %v, want %v", tc.at, got, tc.land)
			}
		})
	}
}
