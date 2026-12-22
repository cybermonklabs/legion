package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// While m verifies, a task whose step waits for the verifying runs no review round (LEGION's rule and
// ruling (a); main's engine guard of #11141 in review and settleReview, which S3's core carries in
// reviewOn and roundAfter): r reviews x and runs at its one review step, where the verifying holds it
// (WaitVerifying, rejoinAttester's hold of a running attester that waited for its attestation), its
// reviewer's row completed at r1 with no decision, its own pull request #45 open at r1. A fact of that
// pull request decides nothing:
//
//   - changes requested: a person's request for changes at r1 is seen (the pull request's SeenAt and
//     SeenID mark it, so an older review cannot decide after it), and it is no decision of r's round:
//     r's row keeps no decision, no fail of x is written, r and x stand as they were, and nothing is
//     emitted, so neither r's run ends failed nor is x told it failed;
//   - approved: a person's approval at r1 is seen the same way, and neither r's row nor the pull
//     request holds an approval;
//   - push: a push to r1 leaves r's round undecided at a completed row, and no review-stuck notice
//     is told.
//
// The control is each fact with r's step waiting for nothing (Wait ""), the record main's unguarded
// rejoin left: the request for changes is r's round's decision, writes r's fail of x and ends r's run
// failed (x is held by the verifying, returnInput, and r with it,
// TestARejectionHoldingAnInputForTheVerifyingHoldsItsAttester); the approval is the round's decision
// and the pull request's approval; the push tells the owner the round stands stuck.
func TestARoundOfATaskWaitingForTheVerifyingDecidesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		event   PullRequestEvent
		seen    bool
		decided func(t *testing.T, s State, effects []Effect)
	}{
		{name: "changes requested", event: heldReview(31, DecisionChangesRequested), seen: true,
			decided: func(t *testing.T, s State, effects []Effect) {
				if d := heldRow(s).Decision; d.State != DecisionChangesRequested || d.Head != "r1" {
					t.Errorf("control: r's row holds the decision %+v, want the request for changes at r1", d)
				}
				if !slices.ContainsFunc(s.Evidence, func(a Attestation) bool {
					return a.Task == "x" && a.Attester == "r" && a.Verdict == VerdictFail && a.ReadHead == "r1"
				}) {
					t.Errorf("control: evidence %+v holds no fail of x by r at r1", s.Evidence)
				}
				if !endsFailed(effects) {
					t.Errorf("control: effects %v end no step failed, want r's run ended failed", effectKinds(effects))
				}
			}},
		{name: "approved", event: heldReview(32, DecisionApproved), seen: true,
			decided: func(t *testing.T, s State, _ []Effect) {
				if d := heldRow(s).Decision; d.State != DecisionApproved || d.Head != "r1" {
					t.Errorf("control: r's row holds the decision %+v, want the approval at r1", d)
				}
				if a := s.PullRequest.Approval; !a.Yes || a.Head != "r1" {
					t.Errorf("control: the pull request's approval is %+v, want yes at r1", a)
				}
			}},
		{name: "push", event: PullRequestEvent{Task: "r", Cause: CausePush},
			decided: func(t *testing.T, s State, effects []Effect) {
				if !slices.ContainsFunc(effects, func(e Effect) bool {
					return e.Kind == EffectNotice && e.Notice.Kind == NoticeReviewStuck && e.Notice.Task == "r"
				}) {
					t.Errorf("control: effects %v tell no review-stuck notice of r", effectKinds(effects))
				}
			}},
	} {
		for _, wait := range []string{WaitVerifying, ""} {
			name := tc.name + ": r waits for the verifying"
			if wait == "" {
				name = tc.name + ": control: r waits for nothing"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				start := heldReviewerState(wait)
				event := tc.event
				event.PullRequest = start.PullRequest
				got, effects := Step(start, NewPullRequest(400, event))
				if wait == "" {
					tc.decided(t, got, effects)
					return
				}
				want := start
				if tc.seen {
					want.PullRequest.SeenAt, want.PullRequest.SeenID = event.Review.Submitted, event.Review.ID
				}
				if got.PullRequest.SeenAt != want.PullRequest.SeenAt || got.PullRequest.SeenID != want.PullRequest.SeenID {
					t.Errorf("the pull request has seen %d/%d, want %d/%d", got.PullRequest.SeenAt, got.PullRequest.SeenID,
						want.PullRequest.SeenAt, want.PullRequest.SeenID)
				}
				if len(effects) != 0 || !reflect.DeepEqual(got.Tasks, want.Tasks) || !reflect.DeepEqual(got.Rows, want.Rows) ||
					len(got.Evidence) != 0 || got.PullRequest.Approval != (Approval{}) {
					t.Errorf("the fact decided r's round: tasks %+v, rows %+v, evidence %+v, approval %+v, effects %v; want r and x "+
						"as they were, r's row with no decision, no evidence, no approval, nothing emitted",
						got.Tasks, got.Rows, got.Evidence, got.PullRequest.Approval, effectKinds(effects))
				}
			})
		}
	}
}

// While r waits for the verifying, a merge-state read of its own pull request that ends the
// technical read its reviewer's row defers (deferredFor: the read finds #45 mergeable at r1) closes
// that read's episode answered (answerTechnicalRead) and tells the owner why r's round stands stuck,
// as main's engine does on that path (finishDeferredReview clears the deferred read and tells
// review-stuck, outside settleReview's guard) and as the read's work point does
// (technicalReadPoint); it settles no round: r and x stand as they were, and no step ends. The
// controls: a merge-state read that ends no deferred read (no mergeability read) closes nothing and
// tells nothing; and a decisive read that ends the deferred read of a reviewer row r keeps at a
// retired reviewer place closes that read and tells nothing, since the round of r's current place
// did not end its wait. The retired place is place 2 of r's line, which a later version of the plan
// gave a tester: the loader keeps a row at a place the line still holds, under whatever role, and
// drops one at a place it no longer holds.
func TestAMergeStateReadEndingTheDeferredReadOfATaskWaitingForTheVerifyingTellsItStuck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		read  string
		place int64
		tells bool
	}{
		{name: "the read finds the pull request mergeable", read: MergeabilityMergeable, place: 1, tells: true},
		{name: "control: the read ends no deferred read", read: "", place: 1},
		{name: "control: the read ends the deferred read of a retired reviewer place", read: MergeabilityMergeable, place: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := heldReviewerState(WaitVerifying)
			deferred := DeferredStuck{Repo: "o/r", Number: 45, Head: "r1", Record: "r-review", Version: 1, Episode: 5}
			waiting := Row{Task: "r", Place: tc.place, Role: Reviewer, Claim: "LEG-7/reviewer", Commit: "r1", Verdict: VerdictFail,
				Completed: 300, Record: "r-review", Version: 1, Decision: ReviewDecision{Deferred: deferred}}
			if tc.place == 1 {
				start.Rows[0] = waiting
			} else {
				start.Tasks[1].Line = append(slices.Clone(start.Tasks[1].Line),
					LineStep{Phase: Testing, Role: Tester, Claim: "LEG-7/tester", Type: TypeTesting})
				start.Rows = append(start.Rows, waiting)
			}
			ref := WorkPoint{Kind: ObligationTechnicalRead, Subject: TechnicalReadSubject("LEG-7", "r", tc.place), Episode: 5}
			start.TechnicalReads, start.LastEffect = []WorkPoint{ref}, 5
			pr := start.PullRequest
			pr.Mergeability = tc.read
			got, effects := Step(start, NewPullRequest(400, PullRequestEvent{Task: "r", PullRequest: pr, Cause: CauseMergeState}))
			if !reflect.DeepEqual(got.Tasks, start.Tasks) || len(got.Evidence) != 0 || endsFailed(effects) ||
				slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectEndStep }) {
				t.Errorf("the read settled r's round: tasks %+v, evidence %+v, effects %v; want r and x as they were, no evidence, no step ended",
					got.Tasks, got.Evidence, effectKinds(effects))
			}
			var closes, notices []Effect
			for _, e := range effects {
				switch e.Kind {
				case EffectClose:
					closes = append(closes, e)
				case EffectNotice:
					notices = append(notices, e)
				}
			}
			kept := rowAt(got.Rows, "r", tc.place, Reviewer).Decision.Deferred
			if tc.read == "" {
				if kept != deferred || len(effects) != 0 || !reflect.DeepEqual(got.TechnicalReads, start.TechnicalReads) {
					t.Errorf("control: the read left the deferred read %+v, technical reads %+v and emitted %v; want all kept and nothing emitted",
						kept, got.TechnicalReads, effectKinds(effects))
				}
				return
			}
			wantClose := core.Close{Kind: ObligationTechnicalRead, Subject: ref.Subject, Episode: 5, Outcome: core.Answered}
			if kept != (DeferredStuck{}) || len(got.TechnicalReads) != 0 || len(closes) != 1 || closes[0].Close != wantClose {
				t.Errorf("the decisive read left the deferred read %+v, technical reads %+v, and closed %v; want the read ended and one close %+v",
					kept, got.TechnicalReads, closes, wantClose)
			}
			told := len(notices) == 1 && notices[0].Notice.Kind == NoticeReviewStuck && notices[0].Notice.Task == "r" &&
				notices[0].Notice.Summary == summaryOf(CauseMergeState)
			if tc.tells && (!told || len(effects) != 2) {
				t.Errorf("the decisive read emitted %v; want the close and one review-stuck notice of r by the merge-state read", effectKinds(effects))
			} else if !tc.tells && (len(notices) != 0 || len(effects) != 1) {
				t.Errorf("the read of a retired place's wait emitted %v; want its close alone, no notice of r's current round", effectKinds(effects))
			}
		})
	}
}

// A person's request for changes on r's round, r's step waiting for nothing, fails x, passed, and
// holds x for m's verifying (returnInput); it holds r too, which waits for that verifying and not for
// its attestation, as main's engine returnAttested does (#11141): once the verifying ends, its release
// gives r its attestation wait back and the settle rejoins it (releaseVerifying). The control is the
// same request for changes once m is done: x returns to its implementation step, and r waits for its
// attestation.
func TestARejectionHoldingAnInputForTheVerifyingHoldsItsAttester(t *testing.T) {
	t.Parallel()
	for _, verifies := range []bool{true, false} {
		name := "m verifies"
		if !verifies {
			name = "control: m is done"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := heldReviewerState("")
			if !verifies {
				start.Tasks[2].State = TaskDone
			}
			event := heldReview(31, DecisionChangesRequested)
			event.PullRequest = start.PullRequest
			got, effects := Step(start, NewPullRequest(400, event))
			x, r := got.Tasks[0], got.Tasks[1]
			if verifies && (x.State != TaskPassed || x.Wait != WaitVerifying || r.State != TaskRunning || r.At != 1 || r.Wait != WaitVerifying) {
				t.Errorf("while m verifies, after the request for changes x = %s waiting for %q and r = %s at %d waiting for %q (effects %v); "+
					"want x passed and r running at its step, each waiting for the verifying", x.State, x.Wait, r.State, r.At, r.Wait, effectKinds(effects))
			}
			if !verifies && (x.State != TaskRunning || x.Pass != 1 || r.Wait != WaitAttestation) {
				t.Errorf("control: after the request for changes x = %s, pass %d, and r waits for %q (effects %v); want x returned to its "+
					"implementation step and r waiting for its attestation", x.State, x.Pass, r.Wait, effectKinds(effects))
			}
		})
	}
}

// heldReview is a person's review of r's own pull request #45 at r1, as state says.
func heldReview(id int64, state string) PullRequestEvent {
	return PullRequestEvent{Task: "r", Cause: CauseReview, Review: Review{Repo: "o/r", Number: 45, ID: id, State: state,
		Head: "r1", Author: "maintainer", CanWrite: true, Submitted: 350, Body: "x fails its review."}}
}

// heldRow is r's reviewer's row at its one step in s.
func heldRow(s State) Row {
	return rowAt(s.Rows, "r", 1, Reviewer)
}

// heldReviewerState is r, a reviewer of x, running at its one review step while m, which needs r,
// verifies at its merge: x passed at x1; r's join holds x at x1 on r's head r1, its reviewer's row is
// completed at r1 with no decision, and r's own pull request #45 is open at r1, the pull request the
// round reads; m's own pull request merged to main at m1. wait is r's step's wait: WaitVerifying,
// where the verifying holds r, or "" for the control.
func heldReviewerState(wait string) State {
	return State{
		Issue: "LEG-7", Tree: "LEG-1", Generation: 3, Owner: "LEG-1/architect", Attests: true, RunningAgentsKnown: true,
		MovedAt:     100,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "r1", Repo: "o/r", Number: 45, Task: "r"},
		Tasks: []Task{
			{ID: "x", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "LEG-7/impl-x", Implements: true,
				Type: TypeImplementation}}, At: 1, State: TaskPassed, PassedHead: "x1"},
			{ID: "r", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: "LEG-7/reviewer", Attests: true, Type: TypeReview}},
				At: 1, State: TaskRunning, Wait: wait, Needs: []string{"x"}, JoinedHead: "r1",
				JoinedInputs: []Input{{Key: "x", Head: "x1"}}, PullState: PullRequestOpen, PullHead: "r1", PullRepo: "o/r", PullNumber: 45},
			{ID: "m", Line: []LineStep{
				{Phase: Implementing, Role: Implementer, Claim: "LEG-7/impl-m", Implements: true, Type: TypeImplementation},
				{Phase: Merging, Role: Merger, Claim: "LEG-7/merger"}},
				At: 2, State: TaskVerifying, Needs: []string{"r"}, PassedHead: "m1", JoinedHead: "m1",
				PullState: PullRequestMerged, PullHead: "m1", PullRepo: "o/r", PullNumber: 32},
		},
		Rows: []Row{{Task: "r", Place: 1, Role: Reviewer, Claim: "LEG-7/reviewer", Commit: "r1", Verdict: VerdictFail, Completed: 300}},
	}
}
