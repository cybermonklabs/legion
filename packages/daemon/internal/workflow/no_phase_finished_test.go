package workflow

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestNoMoveSendsPhaseFinishedAndOwnerStepStartsTheAcceptance(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	versions := map[string]int{}
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	for i, step := range []struct {
		from, to      claim.Role
		word, verdict string
		rejected      bool
	}{
		{claim.RolePlanner, claim.RoleImplementer, "plan", "", false},
		{claim.RoleImplementer, claim.RoleTester, "implement", "", false},
		{claim.RoleTester, claim.RoleImplementer, "test", "fail", false},
		{claim.RoleImplementer, claim.RoleTester, "implement", "", false},
		{claim.RoleTester, claim.RoleReviewer, "test", "pass", false},
		{claim.RoleReviewer, claim.RoleImplementer, "review", "", true},
		{claim.RoleImplementer, claim.RoleTester, "implement", "", false},
		{claim.RoleTester, claim.RoleReviewer, "test", "pass", false},
	} {
		versions[step.word]++
		version := versions[step.word]
		fact := intake.HandoffComplete{Issue: root.Key, Generation: root.Generation, Role: step.from, Claim: wakeTokenOf(t, root.Key, step.from), Summary: "completed", Commit: "head", Verdict: step.verdict, HandoffRecord: uuid.NewString(), HandoffVersion: version}
		if result := applyFacts(t, pool, engine)(fmt.Sprintf("completion-%d", i), fact); result.Refusal != nil {
			t.Fatalf("completion of %s: %+v", step.from, result.Refusal)
		}
		if step.rejected {
			reviewRequestsChanges(t, pool, engine, root.Key)
		}
		starts := roleStartsOf(t, pool, root.Key, step.to)
		want := fmt.Sprintf("Handoff: %s version %d", step.word, version)
		if len(starts) == 0 || !strings.Contains(starts[len(starts)-1].Task, want) {
			t.Fatalf("start of %s = %+v, want %q", step.to, starts, want)
		}
	}
	versions["review"]++
	fact := intake.HandoffComplete{Issue: root.Key, Generation: root.Generation, Role: claim.RoleReviewer, Claim: wakeTokenOf(t, root.Key, claim.RoleReviewer), Summary: "approved", Commit: "head", HandoffRecord: uuid.NewString(), HandoffVersion: versions["review"]}
	if result := applyFacts(t, pool, engine)("final-review", fact); result.Refusal != nil {
		t.Fatalf("review completion: %+v", result.Refusal)
	}
	before := len(issueOutboxOf(t, pool, root.Key, string(record.OutboxKindNotice)))
	beforeController := len(issueOutboxOf(t, pool, root.Key, string(record.OutboxKindControllerNotice)))
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer))
	after := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindNotice))
	if len(after)-before != 1 {
		t.Fatalf("the move into accepting wrote %d notices, want one owner-step", len(after)-before)
	}
	if count := len(issueOutboxOf(t, pool, root.Key, string(record.OutboxKindControllerNotice))); count != beforeController {
		t.Fatalf("the move into accepting wrote %d controller notices", count-beforeController)
	}
	owners := noticesOf(t, pool, root.Key, record.OwnerStepNotice)
	if len(owners) != 1 {
		t.Fatalf("UNKNOWN: acceptance wrote %d owner-step notices, want one", len(owners))
	}
	if owners[0].Role != "acceptance" || owners[0].Phase != phase.Accepting {
		t.Errorf("owner-step = %+v, want the owner's acceptance", owners[0])
	}
	if want := pullRequestLabel + ": " + prName("sjawhar/legion", 42) + " at head"; !strings.Contains(owners[0].Reason, want) {
		t.Errorf("owner-step reason %q does not contain %q", owners[0].Reason, want)
	}
	move(t, pool, engine, root.Key, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{})
	retro := stepRootOf(t, pool, "LEGION-209", phase.Retro)
	implementer := wakeTokenOf(t, retro.Key, claim.RoleImplementer)
	seedPhase(t, pool, record.PhaseRow{Issue: retro.Key, Role: claim.RoleImplementer, Claim: implementer})
	if got := issueOf(t, pool, engine, retro.Key).Phase; got != phase.Retro {
		t.Fatalf("%s stands in %s, want retro before its implementer's request", retro.Key, got)
	}
	back := intake.BackwardMove{Issue: retro.Key, Generation: retro.Generation, Requester: claim.RoleImplementer,
		By: implementer, To: phase.Implementing, Reason: "the retro found a defect"}
	if result := applyFacts(t, pool, engine)("retro-backward", back); result.Refusal != nil {
		t.Fatalf("the implementer's backward move was refused: %+v", result.Refusal)
	}
	if got := issueOf(t, pool, engine, retro.Key).Phase; got != phase.Implementing {
		t.Fatalf("%s stands in %s after the backward move, want implementing", retro.Key, got)
	}
	starts := roleStartsOf(t, pool, retro.Key, claim.RoleImplementer)
	if len(starts) != 1 || starts[0].Phase != phase.Implementing || !strings.Contains(starts[0].Task, back.Reason) {
		t.Fatalf("the backward move's implementer starts = %+v, want one for implementing with the reason", starts)
	}
	for _, key := range []string{root.Key, retro.Key} {
		if got := noticesOf(t, pool, key, "phase-finished"); len(got) != 0 {
			t.Errorf("%s's moves wrote phase-finished notices: %+v", key, got)
		}
	}
}
