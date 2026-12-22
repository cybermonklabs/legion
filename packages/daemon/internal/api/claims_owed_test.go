package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// askOwed posts the owed route's body as the caller names it, so a refusal can be asked for.
func askOwed(h *harness, req OwedRequest) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/claims/owed", req, nil)
}

// owed is what c's own session is told its claim owes now, asked with the secret its registration
// issued it.
func (c liveClaim) owed(t *testing.T) OwedResponse {
	t.Helper()
	recorder := askOwed(c.h, OwedRequest{ClaimToken: c.token, SessionID: c.session, Secret: c.secret})
	if recorder.Code != http.StatusOK {
		t.Fatalf("owed for %s = %d, want 200; body %s", c.token, recorder.Code, recorder.Body)
	}
	var answer OwedResponse
	decodeInto(t, recorder, &answer)
	return answer
}

// owes asserts c owes work, and that the answer names it as want.
func (c liveClaim) owes(t *testing.T, want string) {
	t.Helper()
	if got := c.owed(t); !got.Owes || got.Work != want {
		t.Fatalf("%s owes %+v, want it to owe %q", c.token, got, want)
	}
}

// owesNothing asserts c owes nothing, and that the answer names no work. The architect that owns
// c is no part of what it owes, so it is not read here.
func (c liveClaim) owesNothing(t *testing.T) {
	t.Helper()
	if got := c.owed(t); got.Owes || got.Work != "" {
		t.Fatalf("%s owes %+v, want nothing and no work named", c.token, got)
	}
}

// claimNow is c's claim as its machine holds it now: the claim the owed route and the completion
// route read (authenticated, supervise.Machine.Claim).
func (c liveClaim) claimNow(t *testing.T) supervise.Claim {
	t.Helper()
	return machineOf(t, c).Claim()
}

// machineOf is the machine the daemon supervises c's claim with.
func machineOf(t *testing.T, c liveClaim) *supervise.Machine {
	t.Helper()
	machine, ok := c.h.supervisor.Machine(c.token)
	if !ok {
		t.Fatalf("no machine for %s", c.token)
	}
	return machine
}

func TestClaimOwedFollowsThePhaseAsTheWorkflowMovesTheIssue(t *testing.T) {
	h, engine, _ := newEntryHarness(t)
	owedIssue(t, h)

	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	implementer.owes(t, "the implementing phase of LEGION-208")

	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
		Report: implementer.report("implement", 1)}))
	assertIssuePhase(t, h, phase.Testing)
	implementer.owesNothing(t)

	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	takeStart(t, h, tester.token, "LEGION-208", claim.RoleTester)
	tester.owes(t, "the testing phase of LEGION-208")

	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}))
	assertIssuePhase(t, h, phase.Reviewing)
	tester.owesNothing(t)
	implementer.owesNothing(t)

	// The tester's process is lost and the daemon relaunches it on the same session: the new
	// process holds a new secret and remembers nothing, and it is told what its predecessor was.
	tester.secret = h.registered(h.relaunch(tester.token), tester.session).Secret
	tester.owesNothing(t)

	reviewer := newLiveClaim(t, h, "LEGION-208", claim.RoleReviewer)
	takeStart(t, h, reviewer.token, "LEGION-208", claim.RoleReviewer)
	recordOwedHeadClean(t, h, engine)
	reviewer.owes(t, "the reviewing phase of LEGION-208")

	completion(t, h.complete(completionOf(t, reviewer, "review", headSHA, 1)))
	assertIssuePhase(t, h, phase.Accepting)
	reviewer.owesNothing(t)
}

// Within the role's own phase the answer reads the entry the claim serves against the entry the
// role stands on, its run's, as the workflow core's entry rule reads the entry the completion
// route names (claimServes), so it never tells a claim it owes a completion that rule refuses.
// A reviewer level with its entry whose row records its completion
// owes nothing: its round waits for a review, and the daemon sends a level claim no entry's work.
// The same reviewer raised to an entry the claim does not serve leaves the claim behind it, and it
// owes nothing there either, though the row still records the completion: the route refuses a
// behind claim's completion HANDOFF_STALE_ENTRY, and the daemon sends that entry's work itself
// (workflow.OwedEntry, which admission, the entry sweep, a ready and the silence repair send it
// on). It still owes nothing once that entry's task is queued to it and no turn has confirmed it,
// since the claim serves the entry before it until a turn of the new task begins.
func TestClaimOwedIsNothingWhileTheClaimIsBehindItsEntry(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	ctx := context.Background()
	seedIssueAt(t, h, "LEGION-208", phase.Reviewing)
	reviewer := newLiveClaim(t, h, "LEGION-208", claim.RoleReviewer)
	seedEntry(t, h, "LEGION-208", claim.RoleReviewer, 1)
	takeTask(t, h, reviewer.token, "outbox:entry-1", "review entry 1", 1, 1)
	reviewer.owes(t, "the reviewing phase of LEGION-208")

	if _, err := h.store.Pool().Exec(ctx, `update phases set handoff_commit = 'reviewed'
		where issue = 'LEGION-208' and role = $1`, string(claim.RoleReviewer)); err != nil {
		t.Fatalf("record the reviewer's completion: %v", err)
	}
	reviewer.owesNothing(t)

	seedEntryRun(t, h, "LEGION-208", claim.RoleReviewer, record.RunEntry{Entry: 2, Task: "work this phase entry"})
	if serving := reviewer.claimNow(t).ServingEntry(claim.RoleReviewer); serving != 1 {
		t.Fatalf("the reviewer serves entry %d, want 1: the case's own premise", serving)
	}
	reviewer.owesNothing(t)

	queueTask(t, h, reviewer.token, "outbox:entry-2", "review entry 2", 2, 1)
	if now := reviewer.claimNow(t); now.GivenEntry != 2 || now.ServingEntry(claim.RoleReviewer) != 1 {
		t.Fatalf("the reviewer was given entry %d and serves entry %d, want given 2 and serving 1: the task of entry 2 is queued and unconfirmed",
			now.GivenEntry, now.ServingEntry(claim.RoleReviewer))
	}
	reviewer.owesNothing(t)
}

// The answer reads the record one way (dispatch://INFRA-2746 R1): every claim it tells it owes a
// completion would have that completion taken at the head the pull request stands at, and in each
// shape in which the end-of-turn reminder reminded a role that owed nothing, the role is told it
// owes nothing. Each subtest builds its shape through the daemon's own workflow — completions the
// route takes, a request_backward_move, the reviewer's own review, a conflict the daemon confirms
// and the merge forward it asks, a retro's completion that moves the issue into merging, the
// synchronize that lands that merge, a hold, a move out of the workflow and a close — then asks
// claims/owed, then posts that claim's completion and holds the route's answer to it: taken, or
// the named refusal. Some cases seed an earlier merge request directly: an older record with
// no asked role, a request at another head, a request carried from another phase, or a
// withdrawn request.
// An answer of nothing owed does not say the route refuses: the route also records a completion of
// a phase the daemon moved the issue out of (the workflow core's left-phase rule), and that phase is not
// reminded (R8). An answer of work owed does say the route takes the completion at the head the
// pull request stands at.
func TestClaimOwedIsOwedOnlyWhereTheCompletionRouteTakesACompletion(t *testing.T) {
	// The implementer's completion sent again once it moved the issue on is of implementing, the
	// phase its key names, so it is answered as the same completion.
	t.Run("moved on", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		implementer, _ := implemented(t, h)
		implementer.owesNothing(t)
		refused(t, h.complete(completionOf(t, implementer, "implement", headSHA, 1)), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	})

	t.Run("completion recorded", func(t *testing.T) {
		h, engine, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		reviewer := tested(t, h, tester)
		reviewer.owes(t, "the reviewing phase of LEGION-208")
		request := completionOf(t, reviewer, "review", headSHA, 1)
		completion(t, h.complete(request))
		assertIssuePhase(t, h, phase.Reviewing)
		if row := phaseRowOf(t, h, reviewer.issue, claim.RoleReviewer); row == nil || row.Claim != reviewer.token ||
			row.HandoffRecord != h.writtenRecord(request.Report).ID || row.HandoffCommit != headSHA || row.HandoffSession != reviewer.session ||
			row.Decision == nil || row.Decision.State != "approved" || row.Decision.Head != headSHA {
			t.Fatalf("reviewer row = %+v, want the approval and report at %s from claim %s and session %s", row, headSHA, reviewer.token, reviewer.session)
		}
		reviewer.owesNothing(t)

		recordOwedHeadClean(t, h, engine)
		assertIssuePhase(t, h, phase.Accepting)
		refused(t, h.complete(completionOf(t, reviewer, "review", headSHA, 1)), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	})

	// A hold recorded by the older workflow leaves the tester with no work owed while the ask
	// stands. The hold is not a completion fence at the current head.
	t.Run("merge forward asked", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		tester.owes(t, "the testing phase of LEGION-208")
		legacyMergeForwardAsked(t, h, phase.Testing)
		tester.owesNothing(t)
		completion(t, h.complete(completionOf(t, tester, "test", headSHA, 1)))
		assertIssuePhase(t, h, phase.Reviewing)
	})

	t.Run("implementer asked to merge forward", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		implementer, _ := implemented(t, h)
		legacyMergeForwardAsked(t, h, phase.Testing)
		implementer.owesNothing(t)
		refused(t, h.complete(completionOf(t, implementer, "implement", headSHA, 1)), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	})

	// An ask made in implementing sends no hold: the merge is part of the implementer's own open
	// work there, and its assignment and its completion stand.
	t.Run("merge forward asked in implementing", func(t *testing.T) {
		h, engine, _ := newEntryHarness(t)
		owedIssue(t, h)
		implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
		mergeForwardAsked(t, h, engine, phase.Implementing)
		implementer.owes(t, "the implementing phase of LEGION-208")
		completion(t, h.complete(completionOf(t, implementer, "implement", headSHA, 1)))
		assertIssuePhase(t, h, phase.Testing)
	})

	// The record holds the implementer's ask made in implementing, the implementation step of
	// today's steps (record.MergeForward.Own, as the workflow records it), of the head the pull
	// request stands at and not landed, while the issue stands in testing: that ask covers that
	// step alone (record.MergeForwardOwedAt) and holds no later phase, so the tester owes testing
	// and its completion at that head is taken. Entry to testing now withdraws the ask, so this
	// case seeds the unwithdrawn record directly.
	t.Run("merge forward asked in implementing, issue now in testing", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		recordMergeForward(t, h, record.MergeForward{Head: headSHA, Base: "main", Role: claim.RoleImplementer, Phase: phase.Implementing,
			Own: true, Why: record.ConflictRulesUnread, AskedAt: time.Now()})
		tester.owes(t, "the testing phase of LEGION-208")
		completion(t, h.complete(completionOf(t, tester, "test", headSHA, 1)))
		assertIssuePhase(t, h, phase.Reviewing)
	})

	// Once the merge lands, the tester owes its phase at the head the merge left: a completion at
	// the head the merge replaced is refused for that head (the merge forward's own fence), and
	// one at the new head, naming a handoff of its own, is taken.
	t.Run("merge forward landed", func(t *testing.T) {
		h, engine, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		legacyMergeForwardAsked(t, h, phase.Testing)
		mergeForwardLands(t, h, engine)
		tester.owes(t, "the testing phase of LEGION-208")
		refused(t, h.complete(completionOf(t, tester, "test", headSHA, 1)), http.StatusConflict, "HANDOFF_HEAD_MERGED_FORWARD")
		assertIssuePhase(t, h, phase.Testing)
		completion(t, h.complete(completionOf(t, tester, "test", forwardSHA, 2)))
		assertIssuePhase(t, h, phase.Reviewing)
	})

	// The tester can finish with an older ask still on record. Entry to reviewing withdraws it,
	// so the reviewer owes a review at this head without any merge hold.
	t.Run("entry to reviewing withdraws the testing ask", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		legacyMergeForwardAsked(t, h, phase.Testing)
		reviewer := tested(t, h, tester)
		if asked := recordedMergeForward(t, h); asked == nil || asked.Head != headSHA || asked.Phase != phase.Testing || !asked.Withdrawn {
			t.Fatalf("merge forward = %+v, want the testing ask marked withdrawn", asked)
		}
		if queuedMergeForward(t, h, claim.RoleReviewer, record.MergeForwardHold) ||
			!queuedMergeForward(t, h, claim.RoleImplementer, record.MergeForwardWithdrawn) {
			t.Error("entry to reviewing must notify the implementer of the withdrawal and not hold the reviewer")
		}
		reviewer.owes(t, "the reviewing phase of LEGION-208")
		completion(t, h.complete(completionOf(t, reviewer, "review", headSHA, 1)))
	})

	// The record holds the implementer's ask from an earlier review. The merger starts
	// while that ask is still owed, so it is held rather than asked to perform the same merge.
	// The hold does not fence a completion at the head the pull request stands at.
	t.Run("merger held in merging by another role's earlier ask", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		setIssue(t, h, "LEGION-208", func(issue *record.Issue) { issue.Phase = phase.Reviewing })
		legacyMergeForwardAsked(t, h, phase.Reviewing)
		merger := retroIntoMerging(t, h)
		if asked := recordedMergeForward(t, h); asked == nil || asked.Head != headSHA || asked.Asked() != claim.RoleImplementer ||
			asked.Phase != phase.Reviewing || asked.Landed != "" {
			t.Fatalf("the record's merge forward = %+v, want the implementer's ask of %s made in reviewing, not landed: the case's own premise", asked, headSHA)
		}
		merger.owesNothing(t)
		if !queuedMergeForward(t, h, claim.RoleMerger, record.MergeForwardHold) || queuedMergeForward(t, h, claim.RoleMerger, record.MergeForwardAsk) {
			t.Error("the move into merging did not hold the merger, or asked it: the implementer's ask keeps the merge")
		}
		completion(t, h.complete(mergerCompletion(t, merger, headSHA)))
	})

	// A daemon before cybermonklabs/legion#4979 asked the implementer in every phase and recorded no
	// asked role, so an ask it made in merging reads as the implementer's (record.MergeForward.Asked)
	// and holds the merger until it lands. The merger owes merging until that ask is recorded, and
	// nothing after.
	t.Run("merger held by an ask that records no asked role", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		merger := retroIntoMerging(t, h)
		merger.owes(t, "the merging phase of LEGION-208")
		recordMergeForward(t, h, record.MergeForward{Head: headSHA, Base: "main", Phase: phase.Merging, Why: record.ConflictRulesUnread, AskedAt: time.Now()})
		merger.owesNothing(t)
		completion(t, h.complete(mergerCompletion(t, merger, headSHA)))
	})

	// The control (cybermonklabs/legion#4979): a conflict confirmed in merging asks the merger, whose
	// merge it is, so the merge forward is its own open work, it owes merging, and its completion at
	// the head the pull request stands at is taken.
	t.Run("merger asked to merge forward in merging", func(t *testing.T) {
		h, engine, _ := newEntryHarness(t)
		owedIssue(t, h)
		merger := retroIntoMerging(t, h)
		mergeForwardAsked(t, h, engine, phase.Merging)
		merger.owes(t, "the merging phase of LEGION-208")
		completion(t, h.complete(mergerCompletion(t, merger, headSHA)))
	})

	// The implementer's ask made in reviewing held the merger when the issue entered merging, and
	// its merge has landed since: nothing holds the merger any more, so it owes merging at the
	// head the merge left, and its completion there is taken.
	t.Run("an earlier ask that has landed", func(t *testing.T) {
		h, engine, _ := newEntryHarness(t)
		owedIssue(t, h)
		setIssue(t, h, "LEGION-208", func(issue *record.Issue) { issue.Phase = phase.Reviewing })
		legacyMergeForwardAsked(t, h, phase.Reviewing)
		merger := retroIntoMerging(t, h)
		merger.owesNothing(t)
		mergeForwardLands(t, h, engine)
		merger.owes(t, "the merging phase of LEGION-208")
		completion(t, h.complete(mergerCompletion(t, merger, forwardSHA)))
	})

	// The record's ask of the implementer, made in reviewing and not landed, is of a head the pull
	// request no longer stands at: it holds no role, so the merger owes merging at the head the
	// pull request stands at, and its completion there is taken.
	t.Run("an ask of another head", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		merger := retroIntoMerging(t, h)
		recordMergeForward(t, h, record.MergeForward{Head: otherHeadSHA, Base: "main", Role: claim.RoleImplementer, Phase: phase.Reviewing,
			Why: record.ConflictRulesUnread, AskedAt: time.Now()})
		merger.owes(t, "the merging phase of LEGION-208")
		completion(t, h.complete(mergerCompletion(t, merger, headSHA)))
	})

	// An ask the implementer was told is no longer its work (record.MergeForward.Withdrawn) holds
	// no one, though it is of the head the pull request stands at and has not landed: the tester
	// in testing owes its phase, and its completion at that head is taken. The workflow withdraws
	// no ask made in testing while the issue stands there (workflow's withdrawUnowed and
	// withdrawnBy), so the record is given this one directly.
	t.Run("a withdrawn ask", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		recordMergeForward(t, h, record.MergeForward{Head: headSHA, Base: "main", Role: claim.RoleImplementer, Phase: phase.Testing,
			Why: record.ConflictRulesUnread, AskedAt: time.Now(), Withdrawn: true})
		tester.owes(t, "the testing phase of LEGION-208")
		completion(t, h.complete(completionOf(t, tester, "test", headSHA, 1)))
		assertIssuePhase(t, h, phase.Reviewing)
	})

	t.Run("own backward move", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		reviewer := tested(t, h, tester)
		reviewer.owes(t, "the reviewing phase of LEGION-208")
		movesBack(t, h, reviewer, phase.Implementing)
		assertIssuePhase(t, h, phase.Implementing)
		reviewer.owesNothing(t)
		completion(t, h.complete(completionOf(t, reviewer, "review", headSHA, 1)))
	})

	t.Run("GitHub changes do not settle the reviewer's task", func(t *testing.T) {
		h, engine := newOwedHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		reviewer := tested(t, h, tester)
		reviewer.owes(t, "the reviewing phase of LEGION-208")
		reviewersOwnReview(t, h, engine, reviewer, time.Now())
		assertIssuePhase(t, h, phase.Reviewing)
		reviewer.owes(t, "the reviewing phase of LEGION-208")
		changed := completionOf(t, reviewer, "review", headSHA, 1)
		changed.Verdict = "changes"
		completion(t, h.complete(changed))
		assertIssuePhase(t, h, phase.Implementing)
		reviewer.owesNothing(t)
	})

	// A finished planner's pod was released and woken: the wake's task names no phase, and it
	// waits on the claim unconfirmed while the issue is in implementing.
	t.Run("pending task with no phase", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		planner := planned(t, h)
		queueTask(t, h, planner.token, "outbox:wake", workflow.WakeTask(pods.WakeRoleMessage, "notifications.role.legion-legion-legion-208-planner", workflow.StoppedByRelease), 0, 1)
		if pending := planner.claimNow(t).Pending; pending == nil || pending.Phase != "" || !pending.ConfirmedAt.IsZero() {
			t.Fatalf("the planner holds %+v, want the wake's task of no phase, unconfirmed: the case's own premise", pending)
		}
		planner.owesNothing(t)
		refused(t, h.complete(completionOf(t, planner, "plan", "", 1)), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	})

	// R1's first term alone: the tester works the issue's phase, its row records no completion
	// and stands on an entry, and no merge forward holds it, but its claim has served no run and
	// holds only a task that names no phase, which is none of the issue's current work.
	t.Run("serves no run of this generation", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		seedIssueAt(t, h, "LEGION-208", phase.Testing)
		seedEntry(t, h, "LEGION-208", claim.RoleTester, 1)
		tester := untaskedClaim(t, h, "LEGION-208", claim.RoleTester)
		holdingTask(t, h, tester, supervise.RequestDeliver{Task: workflow.WakeTask(pods.WakeRoleMessage, "notifications.role.legion-legion-legion-208-tester", workflow.StoppedByRelease),
			ID: "outbox:wake", Generation: 1})
		tester.owesNothing(t)
		refused(t, h.complete(completionOf(t, tester, "test", headSHA, 1)), http.StatusConflict, "HANDOFF_NO_RUN")
	})

	t.Run("a changed review report is not owed again", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		reviewer := tested(t, h, tester)
		changed := func(report int) HandoffCompleteRequest {
			req := completionOf(t, reviewer, "review", headSHA, report)
			req.Verdict = "changes"
			return req
		}
		completion(t, h.complete(changed(1)))
		assertIssuePhase(t, h, phase.Implementing)
		reviewer.owesNothing(t)
		refused(t, h.complete(changed(2)), http.StatusConflict, "HANDOFF_RETRY_CHANGED")
	})

	// A finished planner ends a turn of work its architect asked for: a turn no task of the
	// daemon's backs, started by the architect's message while the issue is in implementing.
	t.Run("work outside the phase", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		planner := planned(t, h)
		turnOfItsOwn(t, planner)
		planner.owesNothing(t)
		refused(t, h.complete(completionOf(t, planner, "plan", "", 1)), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	})

	// heldByFailure seeds a stored failure hold without failing the tester's claim. No role works
	// a held phase (record.Issue.RunWorkerAt names none), so the hold alone decides what the tester
	// is owed (a failed claim is answered nothing before the record is read,
	// TestClaimOwedIsNothingOnceTheDaemonHasFailedTheClaim).
	t.Run("a phase no role works", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		heldByFailure(t, h, "LEGION-208", phase.Testing)
		assertIssuePhase(t, h, phase.Held)
		tester.owesNothing(t)
		refused(t, h.complete(completionOf(t, tester, "test", headSHA, 1)), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")
	})

	// The reviewer's own move back to testing raises the tester's entry to a second one on the run
	// it starts, marked as raised by a move back, while the tester's claim still serves the first:
	// the work is to be done again at the same head, so the route refuses the first entry's
	// completion whatever its commit reads (the workflow core's behind-entry clause), and the daemon sends the
	// second entry's task itself.
	t.Run("behind the entry", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		reviewer := tested(t, h, tester)
		movesBack(t, h, reviewer, phase.Testing)
		assertIssuePhase(t, h, phase.Testing)
		if run := entryRunOf(t, h, "LEGION-208", claim.RoleTester); run.Entry.Entry != 2 || !run.Entry.MovedBack {
			t.Fatalf("the tester's run = %+v, want entry 2 raised by a move back: the case's own premise", run.Entry)
		}
		if serving := tester.claimNow(t).ServingEntry(claim.RoleTester); serving != 1 {
			t.Fatalf("the tester serves entry %d, want 1: the case's own premise", serving)
		}
		tester.owesNothing(t)
		refused(t, h.complete(completionOf(t, tester, "test", headSHA, 2)), http.StatusConflict, "HANDOFF_STALE_ENTRY")
	})

	t.Run("an open entry with no completion", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		tester.owes(t, "the testing phase of LEGION-208")
		completion(t, h.complete(completionOf(t, tester, "test", headSHA, 1)))
		assertIssuePhase(t, h, phase.Reviewing)
	})

	// A person moves the child out of the workflow in Dispatch, to each status besides done that
	// takes an issue out of it (record.OutOfWorkflowStatuses, read here so a status added to that
	// list gets its row): the workflow puts the child's phase in done (workflow's leave), a phase
	// no role works, so the tester owes nothing and its completion is refused.
	for _, status := range record.OutOfWorkflowStatuses {
		if status == record.DoneStatus {
			continue
		}
		t.Run("moved out of the workflow to "+status, func(t *testing.T) {
			h, engine, _ := newEntryHarness(t)
			parent := "LEGION-208"
			h.recordIssue(record.Issue{Key: parent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parent,
				Project: testProject, Title: parent, Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress"})
			h.recordIssue(record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parent, Parent: &parent,
				Project: testProject, Title: "LEGION-209", Phase: phase.Testing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress"})
			tester := newLiveClaimIn(t, h, parent, "LEGION-209", claim.RoleTester)
			tester.owes(t, "the testing phase of LEGION-209")
			applyEntryFact(t, h, engine, "moved-out-of-the-workflow", intake.DispatchIssue{Key: "LEGION-209", Status: status, Title: "LEGION-209",
				Parent: parent, ResolvedRepo: "acme/widgets"})
			if child := readIssue(t, h, "LEGION-209"); child == nil || child.Phase != phase.Done {
				t.Fatalf("the child moved out of the workflow to %s = %+v, want it in done: the case's own premise", status, child)
			}
			tester.owesNothing(t)
			refused(t, h.complete(completionOf(t, tester, "test", headSHA, 1)), http.StatusConflict, "CHECK_LOOK_NOT_SERVED")
		})
	}

	// A person closes the root in Dispatch: its tree lingers (completionPosition.lingers), and
	// the root's phase is done.
	t.Run("tree closed", func(t *testing.T) {
		h, engine, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		applyEntryFact(t, h, engine, "closed", intake.DispatchIssue{Key: "LEGION-208", Status: "done", Title: "LEGION-208", ResolvedRepo: "acme/widgets"})
		if root := readIssue(t, h, "LEGION-208"); root == nil || !root.Lingers() {
			t.Fatalf("the closed root = %+v, want its tree lingering: the case's own premise", root)
		}
		tester.owesNothing(t)
		refused(t, h.complete(completionOf(t, tester, "test", headSHA, 1)), http.StatusConflict, "CHECK_LOOK_NOT_SERVED")
	})
}

func TestClaimOwedNamesTheActiveReviewerRerunWhileItsTaskStaysAtTheMerge(t *testing.T) {
	const key = "LEGION-208"
	h, engine := newOwedHarness(t)
	seedIssueAt(t, h, key, phase.Merging)
	seedEntry(t, h, key, claim.RoleReviewer, 1)
	seedEntry(t, h, key, claim.RoleMerger, 1)
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets",
			Number: 42, Branch: claim.IssueBranch(key), Base: "main", HeadSHA: headSHA, Approval: &record.Approval{Yes: true, Head: headSHA}})
	})
	reviewer := newLiveClaim(t, h, key, claim.RoleReviewer)
	takeTask(t, h, reviewer.token, "outbox:77", "review the first entry", 1, 1)
	reviewer.owesNothing(t)
	merger := newLiveClaim(t, h, key, claim.RoleMerger)
	takeTask(t, h, merger.token, "outbox:78", "merge the approved head", 1, 1)
	merger.owes(t, "the merging phase of LEGION-208")

	oweReviewerRerunAfterHeadMove(t, h, engine, key)
	row, start := queuedStart(t, h, key, claim.RoleReviewer)
	if start.Phase != phase.Reviewing || start.Entry <= 1 {
		t.Fatalf("a stale head queued %+v, want a new reviewing entry while the task stays at its merge", start)
	}
	// The same claim still serves its old entry until it takes the new task.
	reviewer.owesNothing(t)
	reviewer.worksTask(t, supervise.RequestDeliver{ID: fmt.Sprintf("outbox:%d", row), Task: start.Task,
		Phase: start.Phase, Entry: start.Entry, Generation: start.Generation})
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		run, found, err := records.RunOfClaim(ctx, tx, key, start.Generation, reviewer.token)
		if err != nil {
			return err
		}
		if !found || run.Entry.Entry != start.Entry || run.Mark != record.RunOpen {
			return fmt.Errorf("the reviewer has run %+v, want the new entry %d open", run, start.Entry)
		}
		return nil
	})
	reviewer.owes(t, "the reviewing phase of LEGION-208")
}

func TestClaimOwedNamesTheRenewedOwnerAcceptanceUntilSignOff(t *testing.T) {
	const key, task = "LEGION-208", plan.DefaultTask
	const generation, place = 1, 5
	h, engine := newOwedHarness(t)
	seedIssueAt(t, h, key, phase.Merging)
	seedPullRequest(t, h, key, headSHA)
	owner := newLiveClaim(t, h, key, claim.RoleArchitect)
	owner.owesNothing(t)

	// Recreate the stored position after the head move's reviewer completion, before the owner
	// run is opened. The real start records the run without a worker's entry.
	seedPullRequest(t, h, key, pushedSHA)
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.SetTaskReruns(ctx, tx, key, generation, task, []int64{place}, "the pull request head changed")
	})
	owner.owesNothing(t)
	issue := readIssue(t, h, key)
	if issue == nil {
		t.Fatal("the fixture has no issue to start the renewed acceptance on")
	}
	h.handoffs.issues = map[string]dispatch.Issue{key: {
		Key: key, ResolvedRepo: issue.Repo, Title: issue.Title, Status: issue.DispatchStatus, LastSeq: issue.LastDispatchSeq,
	}}
	acceptance := record.TaskPlace{Kind: record.PlaceStep, Position: place}
	inEngineFact(t, h, engine, func(ctx context.Context, tx pgx.Tx) error {
		started, err := engine.StartRerunStep(ctx, tx, *issue, task, acceptance, claim.RoleArchitect,
			"Accept the replacement head.", record.ObligationRef{}, 0, time.Time{})
		if err == nil && !started {
			return fmt.Errorf("the renewed acceptance did not start")
		}
		return err
	})

	readAcceptance := func(wantReruns int) record.Run {
		t.Helper()
		var run record.Run
		recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			stored, err := records.Plan(ctx, tx, key, generation)
			if err != nil {
				return err
			}
			m, ok := stored.TaskOf(task)
			if !ok || m.State != record.TaskRunning || m.Place.Kind != record.PlaceMerge || len(m.Reruns) != wantReruns {
				return fmt.Errorf("task = %+v; want the same open merge with %d reruns", m, wantReruns)
			}
			run, _, err = records.LatestRun(ctx, tx, key, acceptance.StepPlace(task))
			return err
		})
		return run
	}
	run := readAcceptance(1)
	if run.Mark != record.RunOpen || run.Role != claim.RoleArchitect || run.Claim != owner.token ||
		run.StartCommit != pushedSHA || run.Entry.Entry != 0 {
		t.Fatalf("renewed acceptance = %+v; want the owner's open run at %s without a worker's entry", run, pushedSHA)
	}
	if got := owner.owed(t); !got.Owes || got.Work == "" || got.Architect != "" {
		t.Errorf("the original architect's owed answer during renewed acceptance = %+v; want acceptance work and no architect above it", got)
	}

	other := newLiveClaim(t, h, "LEGION-209", claim.RoleArchitect)
	other.owesNothing(t)
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", SignOffRequest{
		GrantID: other.grant(t), Issue: key, Task: task,
	}, nil), http.StatusForbidden, "ISSUE_OUTSIDE_TREE")
	if got := readAcceptance(1); got.Ref != run.Ref || got.Mark != record.RunOpen {
		t.Fatalf("foreign sign-off changed the renewed acceptance: %+v", got)
	}
	signOff := func(head string) *httptest.ResponseRecorder {
		body := map[string]string{"grantId": owner.grant(t), "issue": key, "task": task}
		if head != "" {
			body["head"] = head
		}
		return h.request(http.MethodPost, "/legion/v1/signoff", body, nil)
	}
	refused(t, signOff(""), http.StatusConflict, "SIGNOFF_HEAD_REQUIRED")
	const forward = "3333333333333333333333333333333333333333"
	moveHead := func(head string) {
		t.Helper()
		recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			pr, err := records.PullRequestByNumber(ctx, tx, "acme/widgets", 42)
			if err != nil {
				return err
			}
			if pr == nil {
				return errors.New("the acceptance lost its pull request")
			}
			pr.Base, pr.HeadSHA = "main", head
			return records.PutPullRequest(ctx, tx, *pr)
		})
	}
	answer := func(from, to string, carries bool) {
		t.Helper()
		refused(t, signOff(from), http.StatusConflict, "SIGNOFF_HEAD_CHECK_PENDING")
		if got := readAcceptance(1); got.Ref != run.Ref || got.Mark != record.RunOpen {
			t.Fatalf("the pending comparison replaced the original acceptance run: %+v", got)
		}
		var read record.ForwardMergeRead
		recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			pr, err := records.PullRequestByNumber(ctx, tx, "acme/widgets", 42)
			if err != nil {
				return err
			}
			if pr == nil || pr.ForwardRead == nil || !pr.ForwardRead.Carry ||
				pr.ForwardRead.From != from || pr.ForwardRead.Head != to || pr.ForwardRead.Answer != nil {
				return fmt.Errorf("the refused sign-off did not ask for the comparison from %s to %s: %+v", from, to, pr)
			}
			read = pr.ForwardRead.ForwardMergeRead
			return nil
		})
		applyEntryFact(t, h, engine, "signoff-forward-"+read.ID, intake.ForwardMergeComputed{
			Issue: key, Read: read, Answer: dispatch.ForwardMergeAnswer{Read: true, Base: "main-head", From: from, To: to,
				ForwardMergeOnly: carries, BaseMergesOnly: &carries, ConflictMerges: []string{}},
		})
	}
	moveHead(pushedSHA)
	answer(headSHA, pushedSHA, false)
	refused(t, signOff(headSHA), http.StatusConflict, "SIGNOFF_HEAD_MOVED")
	moveHead(forward)
	answer(pushedSHA, forward, true)
	if answer := signOff(pushedSHA); answer.Code != http.StatusOK {
		t.Fatalf("owner's renewed sign-off = %d: %s; want 200", answer.Code, answer.Body)
	}
	if got := readAcceptance(0); got.Ref != run.Ref || got.Mark != record.RunEnded || got.EndCommit != pushedSHA {
		t.Fatalf("renewed sign-off left %+v; want the same acceptance ended at %s", got, pushedSHA)
	}
	owner.owesNothing(t)
}

// oweReviewerRerunAfterHeadMove makes the tester and reviewer stale, then passes the tester so
// the reviewer is next in line while the issue remains at the merge.
func oweReviewerRerunAfterHeadMove(t *testing.T, h *harness, engine *workflow.Engine, key string) {
	t.Helper()
	applyEntryFact(t, h, engine, "head-moved", intake.PullRequestSynchronized{
		Repo: "acme/widgets", Number: 42, Branch: claim.IssueBranch(key), Base: "main", Before: headSHA, HeadSHA: pushedSHA,
		UpdatedAt: time.Now(), Commits: &intake.HeadCommits{From: headSHA, To: pushedSHA, NewWork: true},
	})
	assertIssuePhase(t, h, phase.Merging)
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	row, start := queuedStart(t, h, key, claim.RoleTester)
	tester.worksTask(t, supervise.RequestDeliver{ID: fmt.Sprintf("outbox:%d", row), Task: start.Task,
		Phase: start.Phase, Entry: start.Entry, Generation: start.Generation})
	completion(t, h.complete(completionOf(t, tester, "test", pushedSHA, 1)))
	assertIssuePhase(t, h, phase.Merging)
}

// forwardSHA is the head the implementer's merge of main forward onto headSHA leaves on #42.
const forwardSHA = "f0d0000000000000000000000000000000000aa1"

// otherHeadSHA is a head of #42 the pull request no longer stands at, which a merge forward the
// record keeps can name.
const otherHeadSHA = "a99e0000000000000000000000000000000000ab"

const owedReviewApp = "legion-review[bot]"

func newOwedHarness(t *testing.T) (*harness, *workflow.Engine) {
	t.Helper()
	h, engine, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ReviewAppLogin: owedReviewApp})
	return h, engine
}

// owedIssue records LEGION-208 in implementing on run 1, with its open pull request #42 on
// legion/LEGION-208 onto main at headSHA, the head GitHub's stand-in answers for it.
func owedIssue(t *testing.T, h *harness) {
	t.Helper()
	ctx := context.Background()
	h.recordIssue(record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208",
		Project: testProject, Title: "LEGION-208", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress"})
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "acme/widgets",
			Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: headSHA, CheckedHead: headSHA, Failing: []string{}})
	}); err != nil {
		t.Fatalf("record the pull request: %v", err)
	}
}

func recordOwedHeadClean(t *testing.T, h *harness, engine *workflow.Engine) {
	t.Helper()
	applyEntryFact(t, h, engine, "owed-head-clean", intake.PullRequestMergeability{Repo: "acme/widgets", Number: 42, Base: "main",
		HeadSHA: headSHA, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
}

// retroIntoMerging has the implementer's completion of LEGION-208's retro at headSHA taken, with
// its rating of the plan, which moves the issue from retro into merging, the one move into it, and
// so runs that move's step for a merge forward (workflow's mergeForwardOnEntry). The issue is put
// in retro first, as the reviewer's approval and the architect's sign-off leave it: neither asks
// anything of a merge forward, and nothing is asked in accepting or retro. It has the merger take
// the start the move queued, and answers the merger.
func retroIntoMerging(t *testing.T, h *harness) liveClaim {
	t.Helper()
	setIssue(t, h, "LEGION-208", func(issue *record.Issue) { issue.Phase = phase.Retro })
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "retro done", Commit: headSHA,
		PlanRating: new(3), PlanReason: new("The plan fit the work.")}))
	assertIssuePhase(t, h, phase.Merging)
	merger := newLiveClaim(t, h, "LEGION-208", claim.RoleMerger)
	takeStart(t, h, merger.token, "LEGION-208", claim.RoleMerger)
	return merger
}

// mergerCompletion is merger's completion of merging at commit: merging ends with no handoff
// record, so the completion names its commit alone.
func mergerCompletion(t *testing.T, merger liveClaim, commit string) HandoffCompleteRequest {
	t.Helper()
	return HandoffCompleteRequest{GrantID: merger.grant(t), Summary: "merged", Commit: commit}
}

// recordMergeForward writes asked as the merge forward the record holds for LEGION-208's pull
// request, which keeps all else it holds: an ask this release's workflow does not write, as a
// daemon before cybermonklabs/legion#4979 wrote one with no asked role, one of a head the pull
// request no longer stands at that no synchronize landed, an ask of the implementer made in
// implementing that a move into testing neither asked again nor withdrew, or one made in testing
// and withdrawn there.
func recordMergeForward(t *testing.T, h *harness, asked record.MergeForward) {
	t.Helper()
	_, _, pr := handoffRecord(t, h, "LEGION-208")
	if pr == nil {
		t.Fatal("the record holds no pull request for LEGION-208")
	}
	pr.MergeForward = &asked
	ctx := context.Background()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, *pr)
	}); err != nil {
		t.Fatalf("record the merge forward %+v: %v", asked, err)
	}
}

// legacyMergeForwardAsked seeds a request from a workflow that asked during testing or review.
func legacyMergeForwardAsked(t *testing.T, h *harness, in phase.Phase) {
	t.Helper()
	recordMergeForward(t, h, record.MergeForward{Head: headSHA, Base: "main", Role: claim.RoleImplementer,
		Phase: in, Why: record.ConflictRulesUnread, AskedAt: time.Now()})
}

func completionOf(t *testing.T, c liveClaim, word, commit string, version int) HandoffCompleteRequest {
	t.Helper()
	request := HandoffCompleteRequest{GrantID: c.grant(t), Summary: word + " done", Commit: commit,
		Report: c.report(word, version)}
	switch word {
	case "review":
		request.Verdict = "approve"
	case "test":
		request.Verdict = "pass"
	}
	return request
}

// implemented has the implementer's completion at headSHA taken, which moves LEGION-208 from
// implementing to testing, and has the tester take the start that move queued. It answers both
// claims.
func implemented(t *testing.T, h *harness) (implementer, tester liveClaim) {
	t.Helper()
	implementer = newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	completion(t, h.complete(completionOf(t, implementer, "implement", headSHA, 1)))
	assertIssuePhase(t, h, phase.Testing)
	tester = newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	takeStart(t, h, tester.token, "LEGION-208", claim.RoleTester)
	return implementer, tester
}

// tested has tester's pass at headSHA taken, which moves LEGION-208 to reviewing, and has the
// reviewer take the start that move queued. It answers the reviewer.
func tested(t *testing.T, h *harness, tester liveClaim) liveClaim {
	t.Helper()
	completion(t, h.complete(completionOf(t, tester, "test", headSHA, 1)))
	assertIssuePhase(t, h, phase.Reviewing)
	reviewer := newLiveClaim(t, h, "LEGION-208", claim.RoleReviewer)
	takeStart(t, h, reviewer.token, "LEGION-208", claim.RoleReviewer)
	return reviewer
}

// planned records LEGION-208 in planning on run 1 and has its planner's completion taken, which
// moves the issue to implementing. It answers the planner, whose turn goes on.
func planned(t *testing.T, h *harness) liveClaim {
	t.Helper()
	seedIssueAt(t, h, "LEGION-208", phase.Planning)
	planner := newLiveClaim(t, h, "LEGION-208", claim.RolePlanner)
	planner.owes(t, "the planning phase of LEGION-208")
	completion(t, h.complete(completionOf(t, planner, "plan", "", 1)))
	assertIssuePhase(t, h, phase.Implementing)
	return planner
}

// turnOfItsOwn ends c's turn, which retires the task it held, and starts a turn no task of the
// daemon's backs, as an Envoy message to c's session starts one.
func turnOfItsOwn(t *testing.T, c liveClaim) {
	t.Helper()
	machine := machineOf(t, c)
	ctx := context.Background()
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: c.token}); err != nil {
		t.Fatalf("end the turn of %s: %v", c.token, err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: c.token}); err != nil {
		t.Fatalf("start a turn of %s's own: %v", c.token, err)
	}
}

// movesBack is c's own request_backward_move of its issue to to, as the legion tool sends it.
func movesBack(t *testing.T, h *harness, c liveClaim, to phase.Phase) {
	t.Helper()
	recorder := h.request(http.MethodPost, "/legion/v1/phase/backward",
		PhaseBackwardRequest{GrantID: c.grant(t), To: to, Reason: "the fix does not cover the empty list"}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the move back of %s to %s = %d: %s", c.token, to, recorder.Code, recorder.Body)
	}
}

// reviewersOwnReview is reviewer's own review of #42 at headSHA asking for changes, submitted at
// submitted through the review App, as the review submission route applies it: with the daemon's
// record of it, naming the reviewer's claim and session, the head it was posted at and the entry
// of its round.
func reviewersOwnReview(t *testing.T, h *harness, engine *workflow.Engine, reviewer liveClaim, submitted time.Time) {
	t.Helper()
	applyEntryFact(t, h, engine, "review-changes-requested", intake.PullRequestReview{Repo: "acme/widgets", Number: 42, ID: 1, SubmittedAt: submitted,
		State: "changes_requested", CommitID: headSHA, HeadSHA: headSHA, Author: owedReviewApp, Body: "The empty list is not covered.",
		Submitted: &record.SubmittedReview{Issue: "LEGION-208", Repo: "acme/widgets", Number: 42, Head: headSHA, Event: record.ReviewRequestChanges,
			Claim: reviewer.token, Session: reviewer.session, Entry: roleEntry(t, h, "LEGION-208", claim.RoleReviewer), ReviewID: 1, SubmittedAt: submitted}})
}

// mergeForwardAsked has the workflow confirm that #42's head conflicts with main, as the daemon
// confirms it (dispatch://INFRA-4374): a first CONFLICTING read, and a second one a minute later.
// The base's rules are left unread, which is a reason the daemon acts on a confirmed conflict
// (record.ConflictRulesUnread). The issue keeps its phase, in; the role the daemon asks there -
// the implementer before merging, the merger in merging (cybermonklabs/legion#4979) - is asked to
// merge main forward, the worker of in is held where the hold reaches it and it is not the role
// asked, and the record holds the ask of headSHA made of that role in in, not landed.
func mergeForwardAsked(t *testing.T, h *harness, engine *workflow.Engine, in phase.Phase) {
	t.Helper()
	first := time.Now()
	for i, at := range []time.Time{first, first.Add(time.Minute)} {
		applyEntryFact(t, h, engine, fmt.Sprintf("conflict-read-%d", i), intake.PullRequestMergeability{Repo: "acme/widgets", Number: 42, Base: "main",
			HeadSHA: headSHA, Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, ReadAt: at})
	}
	assertIssuePhase(t, h, in)
	// Written out rather than read from the code under test, so an asker that routes wrong
	// fails here instead of setting the expectation it is checked against.
	asker := claim.RoleImplementer
	if in == phase.Merging {
		asker = claim.RoleMerger
	}
	if asked := recordedMergeForward(t, h); asked == nil || asked.Head != headSHA || asked.Role != asker || asked.Phase != in || asked.Landed != "" {
		t.Fatalf("the record's merge forward = %+v, want the ask of %s made of the %s in %s, not landed", asked, headSHA, asker, in)
	}
	if !queuedMergeForward(t, h, asker, record.MergeForwardAsk) {
		t.Fatalf("the %s was not asked to merge main forward", asker)
	}
	worker := recordtest.LineRole(in)
	if held, want := queuedMergeForward(t, h, worker, record.MergeForwardHold),
		in != phase.Implementing && worker != asker && record.MergeForwardReaches(record.MergeForwardHold, worker); held != want {
		t.Fatalf("the %s of %s was held = %t, want %t", worker, in, held, want)
	}
}

// mergeForwardLands is GitHub's synchronize of #42 from headSHA to forwardSHA, the implementer's
// merge of main forward landing, which the workflow records as the head that merge left
// (record.MergeForward.Landed).
func mergeForwardLands(t *testing.T, h *harness, engine *workflow.Engine) {
	t.Helper()
	applyEntryFact(t, h, engine, "merge-forward-landed", intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardSHA, Before: headSHA, Sender: "legion-implementer[bot]"})
	if asked := recordedMergeForward(t, h); asked == nil || asked.Head != headSHA || asked.Landed != forwardSHA {
		t.Fatalf("the record's merge forward = %+v, want the ask of %s landed at %s", asked, headSHA, forwardSHA)
	}
}

// recordedMergeForward is the merge forward the record holds for LEGION-208's pull request now,
// nil while none stands.
func recordedMergeForward(t *testing.T, h *harness) *record.MergeForward {
	t.Helper()
	_, _, pr := handoffRecord(t, h, "LEGION-208")
	if pr == nil {
		t.Fatal("the record holds no pull request for LEGION-208")
	}
	return pr.MergeForward
}

// queuedMergeForward says whether the outbox holds a merge-forward message of step to role on
// LEGION-208.
func queuedMergeForward(t *testing.T, h *harness, role claim.Role, step record.MergeForwardStep) bool {
	t.Helper()
	var queued int
	if err := h.store.Pool().QueryRow(context.Background(), `select count(*) from outbox
		where kind = $1 and issue = 'LEGION-208' and payload->>'role' = $2 and payload->>'step' = $3`,
		string(record.OutboxKindMergeForward), string(role), string(step)).Scan(&queued); err != nil {
		t.Fatalf("count the merge-forward messages of step %s to the %s: %v", step, role, err)
	}
	return queued > 0
}

// A claim of a role whose phase another role works, or whose issue stands where no role works,
// owes nothing, and the answer names no work: what each role was handed is no part of it. The
// architect works no phase of its own — accepting is its sign_off, not a phase it completes — so it
// owes nothing even in accepting.
func TestClaimOwedIsNothingForARoleWhosePhaseAnotherRoleWorks(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	for _, tc := range []struct {
		issue string
		at    phase.Phase
		role  claim.Role
	}{
		{issue: "LEGION-301", at: phase.Reviewing, role: claim.RoleTester},
		{issue: "LEGION-302", at: phase.Done, role: claim.RoleMerger},
		{issue: "LEGION-303", at: phase.Accepting, role: claim.RoleImplementer},
		{issue: "LEGION-304", at: phase.Accepting, role: claim.RoleArchitect},
		{issue: "LEGION-305", at: phase.Done, role: claim.RoleImplementer},
		{issue: "LEGION-306", at: phase.Admitted, role: claim.RoleArchitect},
	} {
		t.Run(string(tc.role)+" in "+string(tc.at), func(t *testing.T) {
			seedIssueAt(t, h, tc.issue, tc.at)
			c := newLiveClaim(t, h, tc.issue, tc.role)
			if tc.role == claim.RoleArchitect {
				if got := c.owed(t); got != (OwedResponse{}) {
					t.Fatalf("the ordinary architect in %s is told %+v, want nothing and no architect named", tc.at, got)
				}
			} else {
				c.owesNothing(t)
			}
		})
	}
}

// checkerAtStep is the running steps of an issue whose task a stands at the checker's step 2,
// which runs as step (record.RunningStep, as a read of its plan rows answers it).
var checkerAtStep = []record.RunningStep{{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, Role: "checker",
	Phase: phase.Step, Agent: "checker"}}

// At step the role that works the issue is the role of its running step, which the issue names
// (record.Issue.RunningAt), not the phase: the claim of that role, serving the issue's run, owes the
// step, and the claim of another role of the deployment, or of one of Legion's own, serving the
// same run, owes nothing there. The fault is a rule that reads the phase alone, which names no
// role at step, so the running step's own claim would owe nothing.
func TestClaimOwedAtAStepIsTheRunningStepsRoles(t *testing.T) {
	position := positionOf(&record.Issue{Key: "LEGION-208", Phase: phase.Step, Running: checkerAtStep, Generation: 1})
	if got, want := owedBy(supervise.Claim{Role: "checker", ServingGeneration: 1}, position, ""), (OwedResponse{Owes: true, Work: "the step phase of LEGION-208"}); got != want {
		t.Errorf("the checker at its running step owes %+v, want %+v", got, want)
	}
	for _, role := range []claim.Role{"linter", claim.RoleTester, claim.RoleImplementer} {
		if got := owedBy(supervise.Claim{Role: role, ServingGeneration: 1}, position, ""); got.Owes || got.Work != "" {
			t.Errorf("the %s at the checker's step owes %+v, want nothing", role, got)
		}
	}
}

// At step a merge forward holds the role of the running step (record.MergeForwardHolds, which
// reads the step's role from the issue), so the checker the implementer's ask holds at its step
// owes nothing while that merge has not landed, as a tester held in testing owes nothing; once the
// ask lands, the checker owes its step again. The fault is a hold that names the worker from the
// phase alone: at step that names no role, so the held checker would be told it owes its step.
func TestClaimOwedAtAStepIsNothingWhileAMergeForwardHoldsTheStepsRole(t *testing.T) {
	const head = "c0de"
	pr := &record.PullRequest{State: record.PullRequestOpen, Number: 42, HeadSHA: head,
		MergeForward: &record.MergeForward{Head: head, Base: "main", Phase: phase.Step, Role: claim.RoleImplementer, Why: record.ConflictCheckNotGreen}}
	position := positionOf(&record.Issue{Key: "LEGION-208", Phase: phase.Step, Running: checkerAtStep, Generation: 1})
	position.pullRequest = pr
	checker := supervise.Claim{Role: "checker", ServingGeneration: 1}
	if got := owedBy(checker, position, ""); got.Owes || got.Work != "" {
		t.Errorf("the checker held at its step by the implementer's merge forward owes %+v, want nothing", got)
	}
	landed := *pr.MergeForward
	landed.Landed = "d00d"
	pr.MergeForward = &landed
	if got, want := owedBy(checker, position, ""), (OwedResponse{Owes: true, Work: "the step phase of LEGION-208"}); got != want {
		t.Errorf("the checker at its step once the merge forward landed owes %+v, want %+v", got, want)
	}
}

// POST /legion/v1/claims/owed at a step, through the server and the store: the route takes a
// role the deployment defines as a phase worker (isPhaseWorker), and reads the role of the running
// step from the issue's plan rows (record.Issue.Running). In `implementer checker` at step 2, the
// checker's claim owes its step's work, and the claim of the critic, another role of the
// deployment, owes nothing; each is named the architect that owns it, as every phase worker on a
// recorded issue is. A gate that took Legion's six alone would answer both with nothing at all,
// no architect named, and a rule that read the phase alone would owe the checker nothing.
func TestTheOwedRouteAtAStepOwesTheRunningStepsRoleItsWork(t *testing.T) {
	const key = "LEGION-208"
	deployment := checkerDeployment()
	deployment.Roles["critic"] = plan.RoleDef{Name: "critic", Type: plan.TypeReview}
	h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Deployment: deployment})
	seedCheckerStep(t, h, key)
	seedIssueAt(t, h, key, phase.Step)
	seedEntry(t, h, key, "checker", 1)
	architect := newLiveClaim(t, h, key, claim.RoleArchitect)
	for _, tc := range []struct {
		role claim.Role
		owes bool
	}{{"checker", true}, {"critic", false}} {
		t.Run(string(tc.role), func(t *testing.T) {
			worker := newLiveClaim(t, h, key, tc.role)
			takeTask(t, h, worker.token, "outbox:77", "the step of "+key, 1, 1)

			got := worker.owed(t)

			if got.Owes != tc.owes || (got.Work != "") != tc.owes || got.Architect != architect.token {
				t.Fatalf("the %s at the checker's running step is told %+v; want owes %t, work named exactly when owed, and the architect %s",
					tc.role, got, tc.owes, architect.token)
			}
		})
	}
}

// issueReadAt is key's record standing in p at generation as the store reads it where its run has
// no plan rows: with the one running step of the task default at p (record.RunningOf), the step of
// p's own role, so that role works the issue there, as on a run with plan rows of one task.
func issueReadAt(key string, p phase.Phase, generation uint64) *record.Issue {
	issue := record.Issue{Key: key, Phase: p, Generation: generation}
	issue.Running = record.RunningOf(record.PhaseCopy{Phase: p}, false, nil)
	return &issue
}

// positionOf is the position handoffPosition reads for issue, an issue with no plan rows or a plan
// of one task: the issue itself, its completing task standing where the issue's record stands it
// (completionPosition's phase and hold, which owedBy reads the phase a role owes from).
func positionOf(issue *record.Issue) completionPosition {
	return completionPosition{issue: issue, phase: issue.Phase, hold: issue.Hold}
}

// The merger merges (dispatch://INFRA-714): merging is its working phase, with no wait for the
// daemon's merge after it, so a merger whose issue stands in merging with its pull request open
// owes that phase, and the answer names it. The merged pull request is what finishes merging
// (workflow.PhaseFinished) until the merge moves the issue on to verifying, so once its pull
// request is merged the merger owes nothing though the issue still stands in merging.
func TestClaimOwedIsTheMergeUntilTheMergersPullRequestIsMerged(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Merging)
	recordPullRequest(t, h, record.PullRequestOpen)

	merger := newLiveClaim(t, h, "LEGION-208", claim.RoleMerger)
	merger.owes(t, "the merging phase of LEGION-208")

	recordPullRequest(t, h, record.PullRequestMerged)
	assertIssuePhase(t, h, phase.Merging)
	merger.owesNothing(t)
}

// A failed claim's recorded session is told it owes nothing, without checking the secret. The
// answer carries no work or architect; another session is refused (retired_reports_test.go).
func TestClaimOwedIsNothingOnceTheDaemonHasFailedTheClaim(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	tester.owes(t, "the testing phase of LEGION-208")

	recorder, answer := h.turnOutcome(claim.TurnOutcomeRequest{
		ClaimToken: tester.token, SessionID: tester.session, Secret: tester.secret,
		Generation: h.stored(tester.token).Generation, Sequence: 1, Outcome: claim.TurnRefused,
		Message: "400 the provider refused the reminder's turn", HTTPStatus: http.StatusBadRequest, Unprompted: true,
	})
	if recorder.Code != http.StatusOK || !answer.Failed {
		t.Fatalf("the refused reminder's turn = %d %+v, want 200 with the claim failed; body %s", recorder.Code, answer, recorder.Body)
	}
	if state := h.stored(tester.token).State; state != supervise.StateFailed {
		t.Fatalf("the refused reminder's turn left %s %s, want it failed", tester.token, state)
	}
	for _, tc := range []struct {
		name string
		req  OwedRequest
	}{
		{name: "the session it records, with the secret it was issued", req: OwedRequest{ClaimToken: tester.token, SessionID: tester.session, Secret: tester.secret}},
		{name: "the session it records, with another secret", req: OwedRequest{ClaimToken: tester.token, SessionID: tester.session, Secret: "not-the-secret"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := askOwed(h, tc.req)
			if recorder.Code != http.StatusOK {
				t.Fatalf("owed for failed %s = %d, want 200; body %s", tester.token, recorder.Code, recorder.Body)
			}
			var answer OwedResponse
			decodeInto(t, recorder, &answer)
			if answer != (OwedResponse{}) {
				t.Fatalf("owed for failed %s = %+v, want no work or architect", tester.token, answer)
			}
		})
	}
}

// A tester holding an open look of its closed issue's production check owes that look, and the
// answer names it; once the check closes, it owes nothing. Done runs no phase, so the look is the
// whole of what it can owe.
func TestClaimOwedIsTheProductionCheckLookItsTesterHolds(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleTester, false, false)
	tester := newCheckLookClaim(t, h, "LEGION-208", claim.RoleTester, 2)
	tester.owes(t, "the production check of LEGION-208")

	seedCheck(t, h, "LEGION-208", claim.RoleTester, true, false)
	tester.owesNothing(t)
}

// The three sources disagree here. The look the claim serves decides only whether its turn is on
// an open look, and a report reaches the check route only when it names its check
// (checkOpenedAt). A merged close spares the tester's
// claim and opens a look behind its running testing turn: the record holds the look open for the
// tester, while the tester still serves its testing task. That turn has not read the look's task,
// which alone gives the look id a report needs, so the turn owes nothing — not the look, and not
// the testing phase of an issue that is done. Once the look's own task starts a turn, it owes the
// look.
func TestClaimOwedIsNoLookItsTesterHasNotTaken(t *testing.T) {
	h, _, tester, _ := mergedCloseBehindATestingTurn(t)
	tester.owesNothing(t)

	tester.worksLook(t, 1, recordedCheck(t, h, "LEGION-209").OpenedAt)
	tester.owes(t, "the production check of LEGION-209")
}

// The daemon's own delivery of a relaunch's record is no work of the claim's (supervise.HoldsTask,
// dispatch://INFRA-3276): it carries the sentence of what the last let-go ended and no run, no
// entry and no look, so a claim holding it is answered by the record and by what it was left
// serving, as a claim holding nothing is, whether or not a turn has confirmed that delivery. A
// tester left serving a look of a done issue's open check owes that look. A tester in its own open
// phase that was left serving no run serves none (claimServes), so it owes nothing: the completion
// route refuses its completion HANDOFF_NO_RUN (dispatch://INFRA-2746 R1).
func TestClaimOwedReadsTheRelaunchDeliveryAsNoWork(t *testing.T) {
	opened := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	for _, confirmed := range []time.Time{{}, opened.Add(time.Hour)} {
		relaunch := &supervise.Delivery{ID: "relaunch:owed", Task: "Your previous process ended because the process died.", ConfirmedAt: confirmed}
		if !relaunch.Relaunch() || supervise.HoldsTask(relaunch) {
			t.Fatalf("%s reads as a task of the claim's, want the daemon's own delivery of a relaunch's record", relaunch.ID)
		}
		serving := supervise.Claim{Role: claim.RoleTester, Pending: relaunch, ServingCheckLook: supervise.CheckLook{Look: 2, OpenedAt: opened}}
		done := positionOf(&record.Issue{Key: "LEGION-208", Phase: phase.Done})
		done.check = &record.ProductionCheck{Issue: "LEGION-208", OpenedAt: opened, Role: claim.RoleTester, Looks: 2, LookOpen: true}
		if got, want := owedBy(serving, done, ""), (OwedResponse{Owes: true, Work: "the production check of LEGION-208"}); got != want {
			t.Errorf("a tester serving a look and holding %s (confirmed %v) owes %+v, want %+v", relaunch.ID, !confirmed.IsZero(), got, want)
		}
		working := supervise.Claim{Role: claim.RoleTester, Pending: relaunch}
		// The tester works testing there (issueReadAt), so the run it serves alone decides.
		inPhase := positionOf(issueReadAt("LEGION-208", phase.Testing, 1))
		if serving := working.ServingRun(); serving != 0 {
			t.Fatalf("a tester holding %s (confirmed %v) serves run %d, want none: the case's own premise", relaunch.ID, !confirmed.IsZero(), serving)
		}
		if got := owedBy(working, inPhase, ""); got != (OwedResponse{}) {
			t.Errorf("a tester in its open phase holding %s (confirmed %v) and serving no run owes %+v, want nothing", relaunch.ID, !confirmed.IsZero(), got)
		}
	}
}

// A phase task leaves the look a claim served in place (supervise's ServingCheck), and the
// completion route takes a phase's completion from such a claim unless its report names its check
// (checkOpenedAt). So a tester that served a look of a check that has since closed, and holds a
// confirmed testing task in testing again, a root reopened in its linger, owes the testing phase,
// not nothing; while the check still holds its served look open, it owes that look.
func TestClaimOwedIsThePhaseOnceTheCheckHasLeftTheLookItsTesterServed(t *testing.T) {
	opened := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	closed := opened.Add(2 * time.Hour)
	testing := &supervise.Delivery{ID: "testing:3", Task: "Test the change.", Generation: 2, Entry: 3, ConfirmedAt: opened.Add(3 * time.Hour)}
	tester := supervise.Claim{Role: claim.RoleTester, Pending: testing, GivenEntry: 3,
		ServingCheckLook: supervise.CheckLook{Look: 2, OpenedAt: opened}}
	if served := tester.ServingCheck(); served.Look != 2 {
		t.Fatalf("the tester's confirmed testing task serves look %d, want the look it served before, 2, kept in place", served.Look)
	}
	// The tester stands on entry 3, level with the entry it serves, on the run its testing start
	// raised (record.Run.Entry), which only a read of the store builds.
	h := newHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedEntryRun(t, h, "LEGION-208", claim.RoleTester, record.RunEntry{Entry: 3})
	entries := entryRunsOf(t, h, "LEGION-208")
	check := func(closedAt *time.Time) completionPosition {
		position := positionOf(issueReadAt("LEGION-208", phase.Testing, 2))
		position.entries = entries
		position.check = &record.ProductionCheck{Issue: "LEGION-208", OpenedAt: opened, ClosedAt: closedAt, Role: claim.RoleTester, Looks: 2, LookOpen: closedAt == nil}
		return position
	}
	if got, want := owedBy(tester, check(&closed), ""), (OwedResponse{Owes: true, Work: "the testing phase of LEGION-208"}); got != want {
		t.Errorf("a tester whose served look's check closed, holding a confirmed testing task in testing, owes %+v, want %+v", got, want)
	}
	if got, want := owedBy(tester, check(nil), ""), (OwedResponse{Owes: true, Work: "the production check of LEGION-208"}); got != want {
		t.Errorf("a tester whose served look the check still holds open owes %+v, want %+v", got, want)
	}
}

// The route never answers another live claim's work: another claim's token, a wrong secret and
// an unknown claim are each claim.InvalidSecret, and a body naming no claim is a 400 naming the
// field. It also holds the session to the claim's session, which activity does not.
func TestClaimOwedRefusesACallerThatCannotProveItsClaim(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	tester.owes(t, "the testing phase of LEGION-208")

	for _, tc := range []struct {
		name string
		req  OwedRequest
	}{
		{name: "another claim's token", req: OwedRequest{ClaimToken: tester.token, SessionID: implementer.session, Secret: implementer.secret}},
		{name: "a wrong secret", req: OwedRequest{ClaimToken: tester.token, SessionID: tester.session, Secret: "not-the-secret"}},
		{name: "a wrong session", req: OwedRequest{ClaimToken: tester.token, SessionID: implementer.session, Secret: tester.secret}},
		{name: "a claim the daemon does not hold", req: OwedRequest{ClaimToken: "legion-legion-legion-999-tester", SessionID: tester.session, Secret: tester.secret}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantRefusal(t, askOwed(h, tc.req), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
		})
	}
	t.Run("a body naming no claim", func(t *testing.T) {
		wantRefusal(t, askOwed(h, OwedRequest{SessionID: tester.session, Secret: tester.secret}), http.StatusBadRequest, "claimToken is required")
	})
}

// A daemon that reads no issue record answers 500, not "nothing owed": the answer says only what
// the record says, and an empty answer would give a guess as the record's word. The reminder reads
// the 500 as a read that failed, which reminds no one (dispatch://INFRA-2746 R7); the daemon's
// silence sweep sends a quiet worker that owes its phase its task again.
func TestClaimOwedIsAFailureWhereTheDaemonReadsNoIssueRecord(t *testing.T) {
	h := newHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	serveOwedOver(h, nil, record.NewStore())
	recorder := askOwed(h, OwedRequest{ClaimToken: tester.token, SessionID: tester.session, Secret: tester.secret})
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("owed on a daemon with no Pool = %d, want 500; body %s", recorder.Code, recorder.Body)
	}
}

// An ordinary architect still owes nothing on a daemon with no issue reader. Letting an owner's
// retro reach the route must not turn this request into the phase worker's missing-reader failure.
func TestClaimOwedIsNothingForAnOrdinaryArchitectWithoutAnIssueReader(t *testing.T) {
	h := newHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Admitted)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	serveOwedOver(h, nil, record.NewStore())
	if got := architect.owed(t); got != (OwedResponse{}) {
		t.Fatalf("the ordinary architect on a daemon with no issue reader is told %+v, want nothing and no architect named", got)
	}
}

// unreadableIssues is a record store whose read of an issue fails, as a database that is down or
// refuses the read fails it.
type unreadableIssues struct{ record.Store }

func (unreadableIssues) Issue(context.Context, pgx.Tx, string) (*record.Issue, error) {
	return nil, errors.New("the database refused the read")
}

// A daemon that cannot read the claim's issue record answers a failure, not "nothing owed": an
// empty answer on every failed read would give the store's failure as the record's word that the
// claim owes nothing. The reminder reads the failure as a read that failed, which reminds no one
// (dispatch://INFRA-2746 R7), and the daemon's silence sweep sends a quiet worker that owes its
// phase its task again.
func TestClaimOwedIsAFailureWhereTheDaemonCannotReadTheIssueRecord(t *testing.T) {
	h := newHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	serveOwedOver(h, h.store.Pool(), unreadableIssues{record.NewStore()})
	recorder := askOwed(h, OwedRequest{ClaimToken: tester.token, SessionID: tester.session, Secret: tester.secret})
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("owed on a daemon whose issue read fails = %d, want 500; body %s", recorder.Code, recorder.Body)
	}
}

// The answer as the route writes it, built through owedBy from a tester's claim serving run 1 of
// an issue in testing on run 1, which its tree root's architect owns, so the fixture the contracts
// mirror is held to is the handler's own body.
func TestClaimOwedResponseGolden(t *testing.T) {
	position := positionOf(issueReadAt("LEGION-208", phase.Testing, 1))
	golden(t, "owed.json", owedBy(supervise.Claim{Role: claim.RoleTester, ServingGeneration: 1}, position, "legion-legion-legion-208-architect"))
}

// The answer names the architect that owns the claim now, the end of the owner walk the daemon's
// own notices about the claim's issue take (record.OwnerWalk.Architect from the issue itself): a
// child's worker is owned by the child's own architect while that claim holds its role, and once
// the child's architect is retired, by the nearest architect above it whose claim does, here the
// tree root's. It is named whether or not the claim owes. An architect's own ask names none, and
// neither does a worker on an issue the workflow does not record, which has no tree to walk.
func TestClaimOwedNamesTheArchitectThatOwnsTheClaim(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	seedTree(t, h, "LEGION-208", "LEGION-209")
	// A worker owes its phase only while its claim serves the issue's current run (claimServes),
	// and every task it is handed carries that run, so the tree stands on a run of its own
	// (treeGeneration), as admission's first start of it leaves it.
	rootArchitect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	childArchitect := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleArchitect)
	planner := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RolePlanner)
	tester := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleTester)

	planning := "the planning phase of LEGION-209"
	if got, want := planner.owed(t), (OwedResponse{Owes: true, Work: planning, Architect: childArchitect.token}); got != want {
		t.Fatalf("the child's planner is told %+v, want %+v", got, want)
	}
	// The tester owes nothing while the child plans, and the architect that owns it is named all
	// the same.
	if got, want := tester.owed(t), (OwedResponse{Architect: childArchitect.token}); got != want {
		t.Fatalf("the child's tester is told %+v, want %+v", got, want)
	}
	// The child's own architect owns no architect this answer names.
	if got := childArchitect.owed(t); got != (OwedResponse{}) {
		t.Fatalf("the child's architect is told %+v, want nothing at all", got)
	}

	machine, ok := h.supervisor.Machine(childArchitect.token)
	if !ok {
		t.Fatalf("no machine for %s", childArchitect.token)
	}
	if err := machine.Handle(h.ctx, supervise.RequestStop{Claim: childArchitect.token, By: supervise.SuspendedByOperator}); err != nil {
		t.Fatalf("stop %s: %v", childArchitect.token, err)
	}
	if state := h.stored(childArchitect.token).State; state != supervise.StateRetired {
		t.Fatalf("the stopped child architect is %s, want retired: the case's own premise", state)
	}
	if got, want := planner.owed(t), (OwedResponse{Owes: true, Work: planning, Architect: rootArchitect.token}); got != want {
		t.Fatalf("the child's planner, its architect retired, is told %+v, want %+v", got, want)
	}
	if got := rootArchitect.owed(t); got != (OwedResponse{}) {
		t.Fatalf("the root's architect is told %+v, want nothing at all", got)
	}

	stray := newLiveClaim(t, h, "LEGION-999", claim.RoleImplementer)
	if got := stray.owed(t); got != (OwedResponse{}) {
		t.Fatalf("a worker on an unrecorded issue is told %+v, want nothing at all", got)
	}
}

// Two claims of one issue can hold one role: the agent of key a, `…-implementer`, on the tester's
// step, beside the tester's own claim, `…-tester`, of an earlier version of the plan. The tester's
// run names key a's claim at its step's entry. The claim that works that step owes the testing
// phase, and the tester's own claim owes nothing, though it holds the role and stands behind the
// run's entry: the completion route refuses its report of the step (HANDOFF_NOT_THE_STEPS_WORKER),
// and the daemon sends it none of the step's work. The fault is a rule that judges a claim by its
// role alone, under which both claims owe the phase. The twin: a cleared phases row names no
// step, and no run remains open; the completion route judges a report by its role, so both
// claims owe.
func TestClaimOwedIsThePhaseOfTheClaimThatWorksTheStepAlone(t *testing.T) {
	const key = "LEGION-208"
	h, _, _ := newEntryHarness(t)
	keyed, err := claim.NewToken(testProject, key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	runsStep(t, h, key, "a", []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, 2, keyed, 2)
	seedIssueAt(t, h, key, phase.Testing)
	putTesterRow := func(stepTask string, place int) {
		t.Helper()
		if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			if stepTask == "" {
				runs, err := records.OpenRuns(ctx, tx, []string{key})
				if err != nil {
					return err
				}
				if run, found := recordtest.RunOfRole(runs, key, claim.RoleTester); found {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
				}
			}
			if _, err := tx.Exec(ctx, `delete from phases where issue = $1 and role = $2`, key, string(claim.RoleTester)); err != nil {
				return err
			}
			return records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester,
				StepTask: stepTask, StepPlace: place})
		}); err != nil {
			t.Fatalf("seed the tester's row of %s: %v", key, err)
		}
	}
	putTesterRow("a", 2)
	own := newLiveClaim(t, h, key, claim.RoleTester)
	worker := liveClaimOnRole(t, h, key, keyed, claim.RoleTester)

	worker.owes(t, "the testing phase of "+key)
	own.owesNothing(t)

	putTesterRow("", 0)
	worker.owes(t, "the testing phase of "+key)
	own.owes(t, "the testing phase of "+key)
}

// The implementer's phases row of the issue names no claim, while its run raised entry 2 under
// the role's own claim. That claim owes the implementing phase, while a numbered agent,
// `…-implementer-2`, owes nothing there. The worker is the run's, not the row's empty Claim.
// A reader of the row's raw Claim would find no worker, so the numbered agent would owe too.
func TestClaimOwedWhenTheStepRowNamesNoClaimIsThePhaseOfTheRolesOwn(t *testing.T) {
	const key = "LEGION-208"
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, key, phase.Implementing)
	run := seedEntryRun(t, h, key, claim.RoleImplementer, record.RunEntry{Entry: 2, Task: "Implement the change."})
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer,
			StepTask: run.Ref.Task().String(), StepPlace: run.Ref.Position()})
	}); err != nil {
		t.Fatalf("seed the implementer's row of %s: %v", key, err)
	}
	own := newLiveClaim(t, h, key, claim.RoleImplementer)
	numbered, err := claim.AgentToken(testProject, key, claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber))
	if err != nil {
		t.Fatal(err)
	}
	second := liveClaimOnRole(t, h, key, numbered, claim.RoleImplementer)

	own.owes(t, "the implementing phase of "+key)
	second.owesNothing(t)
}

// A current generation's entry run names the worker even when the plan names another claim.
// An earlier generation's entry keeps only the number to raise, never that generation's worker.
func TestACompletionWorkerReadsOnlyItsGenerationsRun(t *testing.T) {
	const key = "LEGION-208"
	for _, generation := range []uint64{1, 2} {
		t.Run(fmt.Sprintf("generation %d", generation), func(t *testing.T) {
			h, _, _ := newEntryHarness(t)
			keyed, err := claim.NewToken(testProject, key, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			runsStep(t, h, key, "a", []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, 2, keyed, 2)
			seedIssueAt(t, h, key, phase.Testing)
			want := keyed
			if generation == 2 {
				want, err = claim.NewToken(testProject, key, claim.RoleTester)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				issue, err := records.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				stored, err := records.Plan(ctx, tx, key, issue.Generation)
				if err != nil {
					return err
				}
				if generation == 2 {
					// The new generation stands at testing before its first start: carry its plan
					// with its task where it stood (record.Store.CarryPlan) and persist its standing
					// directly, without SeedAt opening a tester run.
					if err := records.CarryPlan(ctx, tx, key, issue.Generation, generation, true); err != nil {
						return err
					}
					issue.Generation = generation
					if err := records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.Testing}); err != nil {
						return err
					}
					stored, err = records.Plan(ctx, tx, key, generation)
					if err != nil {
						return err
					}
				}
				entries, err := records.EntryRuns(ctx, tx, []string{key})
				if err != nil {
					return err
				}
				task := stored.Tasks[0]
				position := positionOf(issue)
				position.task, position.at, position.steps, position.merges, position.entries = task.Task, task.Place, stored.Steps[task.Task], true, entries
				if entry := position.roleEntry(claim.RoleTester); entry.Ref.Generation() != 1 || entry.Claim != keyed {
					t.Fatalf("the tester's entry at generation %d = %+v, want generation 1's run under %s", generation, entry, keyed)
				}
				got, err := position.stepWorker(testProject, claim.RoleTester)
				if err != nil {
					return err
				}
				if got != want {
					t.Fatalf("the checking step's worker = %s at generation %d, want %s", got, generation, want)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// liveClaimOnRole is newLiveClaim for the claim token on issue, which holds role though its agent
// is named for another: the claim of a key's agent on role's step. The issue's tree lifecycle is
// open already (newLiveClaim's launch opens it).
func liveClaimOnRole(t *testing.T, h *harness, issue string, token claim.Token, role claim.Role) liveClaim {
	t.Helper()
	m, _, _, err := h.supervisor.Create(h.ctx, supervise.Claim{Token: token, Project: testProject, Tree: issue, Issue: issue, Role: role,
		State: supervise.StateQueued}, "role prompt")
	if err != nil {
		t.Fatalf("create %s: %v", token, err)
	}
	if err := m.Handle(h.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("spawn %s: %v", token, err)
	}
	session := "ses_" + string(token)
	registration := h.registered(h.bootToken(token), session)
	working(t, h, token, issue)
	return liveClaim{h: h, token: token, session: session, secret: registration.Secret, tree: issue, issue: issue}
}
