// A restart of the whole daemon under settings that no longer define a role of the deployment: the
// daemon boots, and an issue of the default steps goes on.
//
// The test boots the whole daemon over the package's broker, the real store, the real outbox and
// the real Dispatch of this package's tests, with the fake runtime and the fake GitHub, and walks
// each issue as the whole-daemon tests of a deployment's roles walk it (deploymentRolesRig,
// deployment_roles_test.go). The restart is the rig's: the same store, the same Dispatch and the
// same ports, each pane outliving the daemon as a tmux pane does, with the settings' roles changed.
package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The daemon boots with checker defined; issue A stands at step 2 of `implementer checker` with its
// checker at work, issue B at step 1 of the same plan with checker next, and issue C of the default
// steps has its planner at work. The daemon restarts with checker taken out of the settings. It
// boots, and C goes on to done, its retro rating the plan 4 with its reason, which the retro's step
// record names.
func TestARestartWithoutARoleBootsAndAnIssueOfTheDefaultStepsGoesOn(t *testing.T) {
	t.Parallel()
	roles := deploymentRoles(t)
	r := newDeploymentRolesRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), roles,
		[]string{"Running checker loses its role", "Implementer waits before dropped verifier", "Default walk finishes after restart"})
	running, waiting, byDefault := r.issues[0].key, r.issues[1].key, r.issues[2].key

	r.on(running)
	r.givePlan("implementer", "checker")
	if first := r.openGate(); first != phase.Implementing {
		t.Fatalf("%s, given `implementer checker`, opened its gate at %s, want implementing", running, first)
	}
	r.work(claim.RoleImplementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Step)
	r.worker(deploymentChecker).take()

	r.on(waiting)
	r.givePlan("implementer", "checker")
	if first := r.openGate(); first != phase.Implementing {
		t.Fatalf("%s, given `implementer checker`, opened its gate at %s, want implementing", waiting, first)
	}
	r.worker(claim.RoleImplementer).take()

	r.on(byDefault)
	if first := r.openGate(); first != phase.Planning {
		t.Fatalf("%s, given no plan, opened its gate at %s, want planning", byDefault, first)
	}
	planner := r.worker(claim.RolePlanner)
	planner.take()

	withoutChecker := slices.DeleteFunc(slices.Clone(roles), func(role config.Role) bool { return role.Name == deploymentChecker })
	r.restartWith(withoutChecker, running, waiting, byDefault)

	r.on(byDefault)
	// A restarted daemon knows no model until the agent answers again (supervise.StreamAnswered).
	planner.ownTurn()
	r.finish(planner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, phase.Implementing)
	r.implement()
	r.test()
	r.review("APPROVED", phase.Accepting)
	r.accept()
	r.retro()
	r.merge()
	waitDeploymentSteps(r.stepRecordsRig, "default", true, []deploymentStepWant{
		{kind: "step", step: 1, role: "planner", typ: "planning", model: stepRecordsModel},
		{kind: "step", step: 2, role: "implementer", typ: "implementation", model: stepRecordsModel},
		{kind: "step", step: 3, role: "tester", typ: "testing", model: stepRecordsModel},
		{kind: "step", step: 4, role: "reviewer", typ: "review", model: stepRecordsModel},
		{kind: "step", step: 5, role: "acceptance", typ: "review", model: stepRecordsModel},
		{kind: "retro", role: "implementer"},
		{kind: "merge", role: "merger"},
	})
}
