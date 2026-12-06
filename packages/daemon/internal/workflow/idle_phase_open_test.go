package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Two claims of one issue can hold the tester's role: the claim the tester's step's own phases row
// names (pods.IdleView.Phases), an agent that started as the implementer, and the tester's own
// claim. Only the claim the step's own row gives the step works the phase (record.StepClaim), so a
// reminder due on the tester's own claim holds no pod (IdleHoldReminder). A role whose row runs no
// step, or that has no row, works its phase in its own claim alone, the role's own token, so the
// other claim, which holds the role, works no phase there.
func TestAPhaseReminderIsArmedOnlyForTheClaimTheStepNames(t *testing.T) {
	t.Parallel()
	const keyed, own = claim.Token("legion-legion-legion-209-implementer"), claim.Token("legion-legion-legion-209-tester")
	unnamed := pods.IdleView{Issue: "LEGION-209", Project: "legion", StepStanding: pods.StepStanding{Phase: phase.Testing}, Generation: 3}
	named, stepless := unnamed, unnamed
	// The run has no plan rows, so its open step is the tester's of plan.DefaultTask at testing's
	// place on today's line (record.RunningOf).
	at, _ := record.PlaceOn(phase.Order, phase.Testing)
	named.Phases = []pods.IdlePhase{{Role: claim.RoleTester, StepTask: plan.DefaultTask, StepPlace: at.Position, Claim: keyed}}
	stepless.Phases = []pods.IdlePhase{{Role: claim.RoleTester, Claim: keyed}}
	for _, c := range []struct {
		name  string
		view  pods.IdleView
		claim pods.IdleClaim
		want  bool
	}{
		{"the claim the row names", named, pods.IdleClaim{Token: keyed, Role: claim.RoleTester, ServingGeneration: 3}, true},
		{"the claim the row names, serving an earlier run", named, pods.IdleClaim{Token: keyed, Role: claim.RoleTester, ServingGeneration: 2}, false},
		{"the tester's own claim, which works no step", named, pods.IdleClaim{Token: own, Role: claim.RoleTester, ServingGeneration: 3}, false},
		{"the tester's own claim where the role has no row", unnamed, pods.IdleClaim{Token: own, Role: claim.RoleTester, ServingGeneration: 3}, true},
		{"the other claim where the role has no row", unnamed, pods.IdleClaim{Token: keyed, Role: claim.RoleTester, ServingGeneration: 3}, false},
		{"the other claim where its row runs no step", stepless, pods.IdleClaim{Token: keyed, Role: claim.RoleTester, ServingGeneration: 3}, false},
		{"the tester's own claim where its row runs no step", stepless, pods.IdleClaim{Token: own, Role: claim.RoleTester, ServingGeneration: 3}, true},
	} {
		if got := idlePhaseOpen(c.view, IdleOpenSteps(c.view), idlePhaseRows(c.view), c.claim); got != c.want {
			t.Errorf("%s: idlePhaseOpen = %t, want %t", c.name, got, c.want)
		}
	}
}
