package workflow

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
)

// Two claims of one issue can hold the tester's role: the claim the tester's phases row names on
// its step (pods.IdleView.Phases), an agent that started as the implementer, and the tester's own
// claim. Only the claim the record gives the step works the phase (record.WorkerClaim), so a
// reminder due on the tester's own claim holds no pod (IdleHoldReminder). A role whose row runs no
// step, or that has no row, works its phase in its own claim alone, the role's own token, so the
// other claim, which holds the role, works no phase there.
func TestAPhaseReminderIsArmedOnlyForTheClaimTheStepNames(t *testing.T) {
	t.Parallel()
	const keyed, own = claim.Token("legion-legion-legion-209-implementer"), claim.Token("legion-legion-legion-209-tester")
	unnamed := pods.IdleView{Issue: "LEGION-209", Project: "legion", StepStanding: pods.StepStanding{Phase: phase.Testing}, Generation: 3}
	named, stepless := unnamed, unnamed
	named.Phases = map[claim.Role]pods.IdlePhase{claim.RoleTester: {Claim: keyed, StepTask: "a"}}
	stepless.Phases = map[claim.Role]pods.IdlePhase{claim.RoleTester: {Claim: keyed}}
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
		if got := idlePhaseOpen(c.view, IdleOpenSteps(c.view), c.claim); got != c.want {
			t.Errorf("%s: idlePhaseOpen = %t, want %t", c.name, got, c.want)
		}
	}
}
