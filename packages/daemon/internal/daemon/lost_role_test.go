// A deployment can drop a future step's role without stopping an active task at boot: a step that
// already runs goes on in its own session, and only the start of a step that comes due fails.
package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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
	// The checker took its task before the restart, so its step is no due start: the boot leaves it
	// at work in its own session, neither failed nor stopped, for as long as its turn runs.
	r.on(running)
	checker := r.worker(deploymentChecker)
	var held api.OperatorClaim
	working := func() bool {
		held = r.d.claim(checker.token)
		return claimHeldIn(held, supervise.StateWorking, nil) && held.Session == checker.session
	}
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, working) {
		t.Fatalf("%s's checker after the restart = %s on %q, want working in its own session %s", running, held.State, held.Session, checker.session)
	}
	for deadline := time.Now().Add(liveSettle); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if !working() {
			t.Fatalf("%s's checker after the restart became %s on %q, want it still working in %s: the boot fails only a due start",
				running, held.State, held.Session, checker.session)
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

// The model arm of the same rule: a step of a role an owner's plan defines, on a model the
// deployment no longer lists, fails at the launch that is due, not at the boot or at the move into
// its step (design row 3). Its spawn spec is refused as the role being unavailable
// (runtime.RoleUnavailable), naming the model and the role, which the machine records as
// CauseRoleUnavailable and the workflow tells the controller without a hold. The control lists the
// model: the same launch builds its spec, on that model.
func TestALaunchOfAPlanRoleOnAModelTheDeploymentNoLongerListsIsRefusedAsUnavailable(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	launch := func(models ...string) (runtime.SpawnSpec, error) {
		s := specs{stateDir: t.TempDir(), project: "s1", prompts: composer, models: models,
			planRole: planRoleOn("LEGION-43", record.PlanRole{Role: "prober", Type: "testing", Model: "m-b", Prompt: "# Prober\n\nProbe the change."})}
		token, err := claim.NewToken("s1", "LEGION-43", "prober")
		if err != nil {
			t.Fatal(err)
		}
		return s.SpawnSpec(context.Background(), supervise.Claim{Token: token, Issue: "LEGION-43", Tree: "LEGION-42", Role: "prober"})
	}

	_, err = launch("m-a")
	var unavailable *runtime.RoleUnavailable
	const want = "the deployment no longer lists model m-b for role prober"
	if !errors.As(err, &unavailable) || unavailable.Reason != want {
		t.Fatalf("the prober's launch on m-b under models [m-a] = %v, want the role refused as unavailable: %q", err, want)
	}
	spec, err := launch("m-a", "m-b")
	if err != nil || spec.Model != "m-b" {
		t.Fatalf("the prober's launch on m-b under models [m-a m-b] = model %q, %v; want its spec on m-b", spec.Model, err)
	}
}
