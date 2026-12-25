package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestTesterFailureAtARecordedConflictCountsAsWorkBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine(Hook{Name: "work-back", On: HookEventWorkBack, Every: 1,
		Roles: []claim.Role{claim.RoleImplementer}, Prompt: "Read the testing result."})
	seedWorkBackIssue(t, pool, headOne)
	marksConflicting(t, pool, engine, headOne)
	pr := recordedPR(t, pool, "LEGION-208")
	if pr.ConflictingHead != headOne {
		t.Fatalf("fixture must hold a confirmed conflict: %+v", pr)
	}
	testerFails(t, pool, engine, "conflicting-head")
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Errorf("phase after the tester fails = %s, want implementing", got)
	}
	if got := backwardMoves(t, pool)["testing-implementing"]; got != 1 {
		t.Errorf("testing-implementing moves = %d, want 1", got)
	}
	if got := hookPrompts(t, pool); len(got) != 1 || got[0].Hook != "work-back" || got[0].Count != 1 {
		t.Errorf("hook prompts = %+v, want one work-back prompt at count 1", got)
	}
}
