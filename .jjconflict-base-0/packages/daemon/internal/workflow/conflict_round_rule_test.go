package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An ask of the implementer that stands at a conflicting head when the issue moves into reviewing
// is withdrawn there, since the daemon defers the conflict for the round (workflow's
// mergeForwardOnEntry, withdrawUnowed): the record keeps the ask marked withdrawn and the reviewer
// is held by nothing. The ask is the tester's round's (legacyRoundAsk), and the tester's pass
// naming no head moves the issue into reviewing.
func TestTheImplementersAskIsWithdrawnIntoTheRound(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", settledGreen("lint"))
	confirmsConflict(t, pool, requiresCurrent)
	legacyRoundAsk(t, pool, conflictConfirmWait, record.ConflictRequiresCurrent)
	result := complete(t, pool, mergingEngineAt(firstConflictRead.Add(4*time.Minute)), "naming no head", intake.HandoffComplete{
		Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: seededClaim(t, claim.RoleTester), Summary: "tested", Verdict: "pass",
		HandoffRecord: "handoff-1", HandoffVersion: 1})
	if result.Refusal != nil {
		t.Fatalf("the tester's completion naming no head was refused %+v, want it recorded", result.Refusal)
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the tester's pass the issue is in %s, want reviewing", got)
	}
	mf := recordedPR(t, pool, "LEGION-208").MergeForward
	if mf == nil || mf.Asked() != claim.RoleImplementer || mf.Landed != "" {
		t.Fatalf("the record's merge forward = %+v, want the tester's round's ask of the implementer, not landed", mf)
	}
	held := false
	for _, message := range mergeForwardMessages(t, pool) {
		if message.Role == claim.RoleReviewer && message.Step == record.MergeForwardHold {
			held = true
		}
	}
	if !mf.Withdrawn || held {
		t.Fatalf("the ask is withdrawn %t and the reviewer held %t, want the ask withdrawn on the move into reviewing and the reviewer held by nothing",
			mf.Withdrawn, held)
	}
}

// The daemon excuses from the pair's count and its hooks only a move with an
// open ask of a merge forward (workflow's openMergeForHead).
// The record holds the conflict confirmed from implementing with no ask (marksConflicting), then
// the tester fails the head and, at it again, the review App requests changes: the fail counts
// its pair and fires the hook.
func TestAMoveAtAConflictingHeadWithNoAskCounts(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine(Hook{Name: "work-back", On: HookEventWorkBack, Every: 1,
		Roles: []claim.Role{claim.RoleImplementer}, Prompt: "Read the testing result."})
	seedWorkBackIssue(t, pool, headOne)
	marksConflicting(t, pool, engine, headOne)
	if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictingHead != headOne || pr.MergeForward != nil {
		t.Fatalf("the record must hold a confirmed conflict at %s with no merge forward asked: %+v", headOne, pr)
	}
	testerFails(t, pool, engine, "conflicting-head")
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("after the tester's fail the issue is in %s, want implementing", got)
	}
	pairs, prompts := backwardMoves(t, pool)["testing-implementing"], len(hookPrompts(t, pool))
	reviewerRequestsChanges(t, pool, engine, "conflicting-head", headOne)
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("after the request for changes the issue is in %s, want implementing", got)
	}
	if pairs != 1 || prompts != 1 {
		t.Fatalf("testing-implementing = %d, hook prompts %d; want 1 and 1", pairs, prompts)
	}
}
