package daemon

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

const (
	repoChecker       claim.Role = "checker"
	repoUnmodelled    claim.Role = "linter"
	repoCheckerPrompt            = "# Checker\n\nRun the issue's acceptance checks against the pull request's head and report pass or fail."
)

func TestEachIssueWalksItsOwnStepsWithARoleOfItsRepository(t *testing.T) {
	t.Parallel()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.Models = []string{planProberModel}
	checkerFile := atomic.Pointer[string]{}
	checkerFile.Store(new("---\ntype: testing\nmodel: " + planProberModel + "\n---\n" + repoCheckerPrompt + "\n"))
	r := newPlanRolesRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 6,
		servingRoleFile(repoChecker, func() string { return *checkerFile.Load() }),
		servingRoleFile(repoUnmodelled, func() string { return "---\ntype: testing\n---\n# Linter\n\nLint the change.\n" }))
	byDefault, checked, reordered, unmodelled, rowsDeleted, refused := r.issues[0].key, r.issues[1].key, r.issues[2].key,
		r.issues[3].key, r.issues[4].key, r.issues[5].key

	r.on(byDefault)
	if first := r.firstStep(); first != phase.Planning {
		t.Fatalf("%s, given no plan, opened its gate at %s, want planning", byDefault, first)
	}
	r.plan()
	r.runStep("implementer", answerPass, phase.Testing)
	r.test()
	r.review("APPROVED", phase.Accepting)
	r.accept()
	r.awaitLaunch(r.token(claim.RoleMerger))
	r.retro()
	r.merge()
	r.waitSteps("the seven records of "+byDefault+", given no plan", func(got stepRecordsRead) error {
		if err := stepsHold(got, stepRecordsSeven); err != nil {
			return err
		}
		return besideTheMerge(got, stepRecordsRating)
	})

	r.on(checked)
	if status, body := r.registerPlan(r.document("plan.md", deploymentPlanOf("implementer", string(repoChecker))), 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's plan `implementer checker`, with checker's role file in the repository = %d %s, want 200", checked, status, body)
	}
	if err := r.walkImplementerThen(repoChecker, planProberModel, repoCheckerPrompt); err != nil {
		t.Fatal(err)
	}
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleTester} {
		token := r.token(role)
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
				t.Fatalf("%s's %s was launched on the plan `implementer checker`, want never", checked, role)
			}
		}
	}
	waitDeploymentSteps(r.stepRecordsRig, "a", true, []deploymentStepWant{
		{kind: "step", step: 1, role: "implementer", typ: "implementation", model: stepRecordsModel},
		{kind: "step", step: 2, role: string(repoChecker), typ: "testing", model: planProberModel},
		{kind: "retro", role: "implementer"},
		{kind: "merge", role: "merger"},
	})

	r.on(reordered)
	r.givePlan("implementer", "reviewer", "tester")
	if first := r.firstStep(); first != phase.Implementing {
		t.Fatalf("%s, given `implementer reviewer tester`, opened its gate at %s, want implementing", reordered, first)
	}
	r.runStep("implementer", answerPass, phase.Reviewing)
	r.review("APPROVED", phase.Testing)
	r.work(claim.RoleTester, "test", testCompletion(stepRecordsHead), r.lastStepInto())
	r.awaitLaunch(r.token(claim.RoleMerger))
	r.retro()
	r.merge()
	waitDeploymentSteps(r.stepRecordsRig, "a", true, []deploymentStepWant{
		{kind: "step", step: 1, role: "implementer", typ: "implementation", model: stepRecordsModel},
		{kind: "step", step: 2, role: "reviewer", typ: "review", model: stepRecordsModel},
		{kind: "step", step: 3, role: "tester", typ: "testing", model: stepRecordsModel},
		{kind: "retro", role: "implementer"},
		{kind: "merge", role: "merger"},
	})

	t.Run("control 1: a role whose file names no model", func(t *testing.T) {
		r.on(unmodelled)
		r.givePlan("implementer", string(repoUnmodelled))
		if first := r.firstStep(); first != phase.Implementing {
			t.Fatalf("%s, given `implementer linter`, opened its gate at %s, want implementing", unmodelled, first)
		}
		r.runStep("implementer", answerPass, phase.Step)
		linter := r.worker(repoUnmodelled)
		if model := lastLaunch(t, r.rt, linter.token).Model; model != "" {
			t.Fatalf("the linter's spawn spec names the model %q, want none: its file names none", model)
		}
		linter.take()
		r.finish(linter, "", api.HandoffCompleteRequest{Summary: "every lint holds", Commit: stepRecordsHead, Verdict: "pass"}, r.lastStepInto())
		r.retro()
		r.merge()
		waitDeploymentSteps(r.stepRecordsRig, "a", true, []deploymentStepWant{
			{kind: "step", step: 1, role: "implementer", typ: "implementation", model: stepRecordsModel},
			{kind: "step", step: 2, role: string(repoUnmodelled), typ: "testing", model: stepRecordsModel},
			{kind: "retro", role: "implementer"},
			{kind: "merge", role: "merger"},
		})
	})

	t.Run("control 2: the plan rows deleted before the gate opens", func(t *testing.T) {
		r.on(rowsDeleted)
		if status, body := r.registerPlan(r.document("plan.md", deploymentPlanOf("implementer", string(repoChecker))), 1); status != http.StatusOK {
			t.Fatalf("register_plan of %s's plan `implementer checker` = %d %s, want 200", rowsDeleted, status, body)
		}
		r.deletePlanRows()
		err := r.walkImplementerThen(repoChecker, planProberModel, repoCheckerPrompt)
		if want := rowsDeleted + "'s gate opened and its first step is planning"; err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("the walk's assertion on %s, whose plan rows were deleted before its gate opened, says %v; want it to say %q", rowsDeleted, err, want)
		}
		r.awaitLaunch(r.token(claim.RolePlanner))
	})

	t.Run("control 3: checker's file taken out of the repository", func(t *testing.T) {
		checkerFile.Store(new(""))
		r.on(refused)
		status, body := r.registerPlan(r.document("plan.md", deploymentPlanOf("implementer", string(repoChecker))), 1)
		if status != http.StatusConflict || !strings.Contains(body, "PLAN_REFUSED") || !strings.Contains(body, string(repoChecker)) {
			t.Fatalf("register_plan of `implementer checker` with checker's file out of the repository = %d %s, want 409 PLAN_REFUSED naming checker", status, body)
		}
	})
}
