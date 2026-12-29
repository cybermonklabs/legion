package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestATesterCanPassWithoutNamingAHeadDuringAConflict(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", settledGreen("lint"))
	confirmsConflict(t, pool)
	if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictingHead != conflictHead {
		t.Fatalf("confirmed conflict at %q, want %s", pr.ConflictingHead, conflictHead)
	}
	result := complete(t, pool, mergingEngineAt(firstConflictRead.Add(4*time.Minute)), "naming no head", intake.HandoffComplete{
		Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: seededClaim(t, claim.RoleTester), Summary: "tested", Verdict: "pass",
		HandoffRecord: "handoff-1", HandoffVersion: 1})
	if result.Refusal != nil {
		t.Fatalf("the tester's completion naming no head was refused %+v, want it recorded", result.Refusal)
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the tester's pass the issue is in %s, want reviewing", got)
	}
	if row := entryRow(t, pool, claim.RoleTester); !row.Completed() || row.HandoffCommit != "" || row.Verdict != "pass" || row.HandoffRecord != "handoff-1" {
		t.Fatalf("the tester's row = %+v, want its pass naming no commit and handoff-1 recorded", row)
	}
}

func TestMovesBackAtAConflictingHeadStillCount(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine(Hook{Name: "work-back", On: HookEventWorkBack, Every: 1,
		Roles: []claim.Role{claim.RoleImplementer}, Prompt: "Read the testing result."})
	seedWorkBackIssue(t, pool, headOne)
	marksConflicting(t, pool, engine, headOne)
	if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictingHead != headOne {
		t.Fatalf("the record must hold a confirmed conflict at %s: %+v", headOne, pr)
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
	if reviews := backwardMoves(t, pool)["reviewing-implementing"]; pairs != 1 || reviews != 1 || prompts != 1 {
		t.Fatalf("testing-implementing = %d, reviewing-implementing = %d, hook prompts %d; want 1 of each", pairs, reviews, prompts)
	}
}
