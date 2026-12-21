package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Every custom step runs as phase.Step, so the reminder follows the claim's stored run and role.
func TestAPhaseReminderIsArmedForTheDeploymentRoleThatRuns(t *testing.T) {
	t.Parallel()
	const checker claim.Role = "checker"
	atStep := pods.IdleView{Issue: "LEGION-208", Project: "legion", StepStanding: pods.StepStanding{Phase: phase.Step, Planned: true,
		Running: []pods.RunningRow{{Task: "a", Kind: "step", Position: 2, Role: string(checker), At: 2}}}, Generation: 3}
	atTesting := pods.IdleView{Issue: "LEGION-208", Project: "legion", StepStanding: pods.StepStanding{Phase: phase.Testing, Planned: true,
		Running: []pods.RunningRow{{Task: "a", Kind: "step", Position: 2, Role: "tester", At: 2}}}, Generation: 3}
	for _, c := range []struct {
		name  string
		view  pods.IdleView
		claim pods.IdleClaim
		want  bool
	}{
		{"the checker at step, serving the current run", atStep, pods.IdleClaim{Token: "legion-legion-legion-208-checker", Role: checker, ServingGeneration: 3,
			WorkTask: "a", WorkRole: checker, WorkPhase: phase.Step}, true},
		{"the checker at step, serving an earlier run", atStep, pods.IdleClaim{Token: "legion-legion-legion-208-checker", Role: checker, ServingGeneration: 2,
			WorkTask: "a", WorkRole: checker, WorkPhase: phase.Step}, false},
		{"the implementer at step", atStep, pods.IdleClaim{Token: "legion-legion-legion-208-implementer", Role: claim.RoleImplementer, ServingGeneration: 3,
			WorkTask: "a", WorkRole: claim.RoleImplementer, WorkPhase: phase.Implementing}, false},
		{"the tester at testing, serving the current run", atTesting, pods.IdleClaim{Token: "legion-legion-legion-208-tester", Role: claim.RoleTester, ServingGeneration: 3,
			WorkTask: "a", WorkRole: claim.RoleTester, WorkPhase: phase.Testing}, true},
	} {
		if got := idlePhaseOpen(c.view, IdleOpenSteps(c.view), c.claim); got != c.want {
			t.Errorf("%s: idlePhaseOpen = %t, want %t", c.name, got, c.want)
		}
	}
}

// A reminder requires the claim's stored open run, not merely a matching role and generation.
func TestAPhaseReminderIsArmedOnlyForTheClaimTheStepNames(t *testing.T) {
	t.Parallel()
	const keyed, own = claim.Token("legion-legion-legion-209-implementer"), claim.Token("legion-legion-legion-209-tester")
	const acme = claim.Token("legion-acme-legion-209-implementer")
	view := pods.IdleView{Issue: "LEGION-209", Project: "legion", Generation: 3,
		StepStanding: pods.StepStanding{Phase: phase.Testing, Planned: true,
			Running: []pods.RunningRow{{Task: "a", Kind: "step", Position: 2, Role: "tester", Agent: "implementer"}}}}
	for _, c := range []struct {
		name  string
		claim pods.IdleClaim
		want  bool
	}{
		{"the claim the open run names", pods.IdleClaim{Token: keyed, Role: claim.RoleTester, ServingGeneration: 3,
			WorkTask: "a", WorkRole: claim.RoleTester, WorkPhase: phase.Testing}, true},
		{"the claim the open run names, serving an earlier generation", pods.IdleClaim{Token: keyed, Role: claim.RoleTester, ServingGeneration: 2,
			WorkTask: "a", WorkRole: claim.RoleTester, WorkPhase: phase.Testing}, false},
		{"the tester's own claim, which works no step", pods.IdleClaim{Token: own, Role: claim.RoleTester, ServingGeneration: 3}, false},
		{"the other claim where the role works no open run", pods.IdleClaim{Token: keyed, Role: claim.RoleTester, ServingGeneration: 3}, false},
		{"another project's claim has no work projection in this project", pods.IdleClaim{Token: acme, Role: claim.RoleTester, ServingGeneration: 3}, false},
		{"the own claim's boot-opened run", pods.IdleClaim{Token: own, Role: claim.RoleTester, ServingGeneration: 3,
			WorkTask: "a", WorkRole: claim.RoleTester, WorkPhase: phase.Testing}, true},
		{"another task of the same role", pods.IdleClaim{Token: keyed, Role: claim.RoleTester, ServingGeneration: 3,
			WorkTask: "b", WorkRole: claim.RoleTester, WorkPhase: phase.Testing}, false},
		{"another phase of the same claim", pods.IdleClaim{Token: keyed, Role: claim.RoleTester, ServingGeneration: 3,
			WorkTask: "a", WorkRole: claim.RoleTester, WorkPhase: phase.Retro}, false},
	} {
		if got := idlePhaseOpen(view, IdleOpenSteps(view), c.claim); got != c.want {
			t.Errorf("%s: idlePhaseOpen = %t, want %t", c.name, got, c.want)
		}
	}
}

func TestAStandingRunWaitSkipsOnlyTheIdleReminderHold(t *testing.T) {
	t.Parallel()
	view := idleChild()
	view.StepStanding = pods.StepStanding{Phase: phase.Implementing, Planned: true,
		Running: []pods.RunningRow{{Task: "a", Kind: "step", Position: 1, Role: "implementer", Agent: "implementer"}}}
	view.Claims[0].WorkTask, view.Claims[0].WorkRole, view.Claims[0].WorkPhase = "a", claim.RoleImplementer, phase.Implementing
	view.Claims[0].ActivityNextReminderAt = idleNow
	if got := IdleRelease(view, idleNow, idlePeriod, runtime.PodImageConfigured, false); got.Hold != IdleHoldReminder {
		t.Fatalf("control held for %s, want the due reminder", got.Hold)
	}
	view.Claims[0].WaitStanding = true
	if got := IdleRelease(view, idleNow, idlePeriod, runtime.PodImageConfigured, false); !got.Release {
		t.Fatalf("the declared wait retained the pod for %s", got.Hold)
	}
	view.Claims[0].ActivityBackground = true
	if got := IdleRelease(view, idleNow, idlePeriod, runtime.PodImageConfigured, false); got.Hold != IdleHoldBackgroundWork {
		t.Fatalf("a wait released active background work: %+v", got)
	}
}
