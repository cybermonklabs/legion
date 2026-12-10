package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A phase reminder is armed in the claim of the worker of the issue's open phase that serves the
// issue's current generation (idlePhaseOpen), and at step that worker is the role of the running
// step, which the idle view reads with the issue (pods.IdleView's StepStanding, IdleOpenSteps) and
// no phase names. The generation is held for both: a checker serving an earlier run is not the
// worker of this one. At a phase of Legion's the phase names the worker, as before.
func TestAPhaseReminderIsArmedForTheDeploymentRoleThatRuns(t *testing.T) {
	t.Parallel()
	const checker claim.Role = "checker"
	atStep := pods.IdleView{Issue: "LEGION-208", Project: "legion", StepStanding: pods.StepStanding{Phase: phase.Step, Planned: true,
		Running: []pods.RunningRow{{Task: "a", Kind: record.PlaceStep, Position: 2, Role: string(checker), At: 2}}}, Generation: 3}
	atTesting := pods.IdleView{Issue: "LEGION-208", Project: "legion", StepStanding: pods.StepStanding{Phase: phase.Testing}, Generation: 3}
	for _, c := range []struct {
		name  string
		view  pods.IdleView
		claim pods.IdleClaim
		want  bool
	}{
		{"the checker at step, serving the current run", atStep, pods.IdleClaim{Token: "legion-legion-legion-208-checker", Role: checker, ServingGeneration: 3}, true},
		{"the checker at step, serving an earlier run", atStep, pods.IdleClaim{Token: "legion-legion-legion-208-checker", Role: checker, ServingGeneration: 2}, false},
		{"the implementer at step", atStep, pods.IdleClaim{Token: "legion-legion-legion-208-implementer", Role: claim.RoleImplementer, ServingGeneration: 3}, false},
		{"the tester at testing, serving the current run", atTesting, pods.IdleClaim{Token: "legion-legion-legion-208-tester", Role: claim.RoleTester, ServingGeneration: 3}, true},
	} {
		if got := idlePhaseOpen(c.view, IdleOpenSteps(c.view), c.claim); got != c.want {
			t.Errorf("%s: idlePhaseOpen = %t, want %t", c.name, got, c.want)
		}
	}
}

// Two claims of one issue can hold the tester's role: the claim of the open run of the tester's
// step (pods.IdleView.Runs), an agent that started as the implementer, and the tester's own claim.
// Only the claim of that run works the phase, so a reminder due on the tester's own claim holds no
// pod (IdleHoldReminder). A role that works no open run works its phase in its own claim alone, the
// role's own token, and so does a role whose run names another project's claim (a run of that
// project's issue on a shared database), so the other claim, which holds the role, works no phase
// there.
func TestAPhaseReminderIsArmedOnlyForTheClaimTheStepNames(t *testing.T) {
	t.Parallel()
	const keyed, own = claim.Token("legion-legion-legion-209-implementer"), claim.Token("legion-legion-legion-209-tester")
	const acme = claim.Token("legion-acme-legion-209-implementer")
	unnamed := pods.IdleView{Issue: "LEGION-209", Project: "legion", StepStanding: pods.StepStanding{Phase: phase.Testing}, Generation: 3}
	named, other := unnamed, unnamed
	named.Runs = map[claim.Role]claim.Token{claim.RoleTester: keyed}
	other.Runs = map[claim.Role]claim.Token{claim.RoleTester: acme}
	for _, c := range []struct {
		name  string
		view  pods.IdleView
		claim pods.IdleClaim
		want  bool
	}{
		{"the claim the open run names", named, pods.IdleClaim{Token: keyed, Role: claim.RoleTester, ServingGeneration: 3}, true},
		{"the claim the open run names, serving an earlier run", named, pods.IdleClaim{Token: keyed, Role: claim.RoleTester, ServingGeneration: 2}, false},
		{"the tester's own claim, which works no step", named, pods.IdleClaim{Token: own, Role: claim.RoleTester, ServingGeneration: 3}, false},
		{"the tester's own claim where the role works no open run", unnamed, pods.IdleClaim{Token: own, Role: claim.RoleTester, ServingGeneration: 3}, true},
		{"the other claim where the role works no open run", unnamed, pods.IdleClaim{Token: keyed, Role: claim.RoleTester, ServingGeneration: 3}, false},
		{"another project's claim the run names", other, pods.IdleClaim{Token: acme, Role: claim.RoleTester, ServingGeneration: 3}, false},
		{"the tester's own claim where the run names another project's claim", other, pods.IdleClaim{Token: own, Role: claim.RoleTester, ServingGeneration: 3}, true},
	} {
		if got := idlePhaseOpen(c.view, IdleOpenSteps(c.view), c.claim); got != c.want {
			t.Errorf("%s: idlePhaseOpen = %t, want %t", c.name, got, c.want)
		}
	}
}
