// A deployment can drop a future step's role without stopping an active task at boot.
package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestARestartWithoutARoleFailsOnlyTheDueStart(t *testing.T) {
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

	for key, want := range map[string]phase.Phase{running: phase.Step, waiting: phase.Implementing} {
		if got := r.d.state().Issues[key]; got.Phase != want || got.HoldReason != "" {
			t.Fatalf("%s after restart = %s with hold %q, want %s with no task hold", key, got.Phase, got.HoldReason, want)
		}
	}
	r.on(waiting)
	implementer := r.worker(claim.RoleImplementer)
	implementer.ownTurn()
	r.finish(implementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Step)
	testwait.Eventually(t, "the now-due checker to report why its start failed", func() bool {
		var state, why string
		err := r.st.Pool().QueryRow(context.Background(), `select state, failure from claims where token = $1`,
			string(r.tokenOf(waiting, deploymentChecker))).Scan(&state, &why)
		return err == nil && state == string(supervise.StateFailed) && strings.Contains(why, "the deployment no longer defines the role checker")
	})
	if got := r.d.state().Issues[waiting]; got.Phase != phase.Step || got.HoldReason != "" {
		t.Fatalf("%s after the checker failed to start = %s with hold %q, want step without a hold", waiting, got.Phase, got.HoldReason)
	}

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
