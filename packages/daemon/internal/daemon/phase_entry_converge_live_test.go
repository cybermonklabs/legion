//go:build e2e

package daemon

import (
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

//nolint:paralleltest // the live fixture restores the process environment.
func TestAPhaseEntryConvergesOnARunningDaemonLive(t *testing.T) {
	nats := os.Getenv(liveNATSURLEnv)
	if nats == "" {
		t.Skip("scripts/e2e/phase-entry-converge.sh supplies the broker")
	}
	fixtureenv.Live(t)
	r, client := newAttestationRigOn(t, nats, os.Getenv(proofCheckoutEnv))
	branch := claim.IssueBranch(r.key) + ".a"
	base := r.repo.Head(t, "main")
	old := r.repo.Commit(t, branch, map[string]string{"input.txt": "broken\n"}, "Implement the input")
	checkBranch := claim.IssueBranch(r.key) + ".check"
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+checkBranch, old)
	provider, pull := attestationPull(r, checkBranch, old, base)
	pullResult := &report.ResultPullRequest{Repository: liveRepo, Number: pull}
	verification := r.document("verification.md", `:::check{#joined-proof when="before_merge" surface="cli" run="check the input" negative_control="The original input fails the check."}
The check must pass on the current pull request head.
::::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	ref := "dispatch://" + r.key + "/artifact/plan-md#b-"
	plan := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false"}
Implement the input.
::::

:::plan_task{#c role="tester" needs=%[1]q attests=%[1]q}
Check the input on the pull request and name it if it fails.
::::

:::plan_task{#review role="reviewer" needs=%[2]q attests=%[2]q}
Review the tested revision.
::::
`, ref+"a", ref+"c"))
	if status, body := r.registerPlan(plan, 1); status != http.StatusOK {
		t.Fatalf("register the task plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	var repaired string
	var firstTester, currentTester attestationTask
	r.step("a-failed-check-returns-the-input-to-implementation", func() {
		implementer := takeAttestationTask(r, client, "a", claim.RoleImplementer, "", 0)
		snapshot := readTypedPlan(t, client, r.key)
		if tester := typedPlanSlot(t, snapshot, "c"); tester.Ready || tester.LaunchReady || tester.Attempt != "" {
			t.Fatalf("tester %v can start before implementation reports", tester)
		}
		implemented := implementer.submit(t, client, report.Facts{Summary: "Implemented the input.", Commit: old, Body: "{}", PullRequest: pullResult})
		implementer.worker.endTurn()
		firstTester = takeAttestationTask(r, client, "c", claim.RoleTester, old, 0)
		requireAttestationInputs(t, readTypedPlan(t, client, r.key), firstTester.start.Run,
			[]dispatch.WorkflowInput{{Attempt: implemented.Run, Attests: true}})
		firstTester.submit(t, client, report.Facts{Summary: "The input fails.", Commit: old, Verdict: "pass", Body: "{}", FailedTasks: []string{"a"}})
		recordAttestationCheck(r, old, "fail")
		awaitAttestationCheck(r, client, old, "no", "fail")
		firstTester.worker.endTurn()
		fixer := takeAttestationTask(r, client, "a", claim.RoleImplementer, "", 0)
		if fixer.start.Run == implementer.start.Run {
			t.Fatalf("the failed check reused implementation attempt %s", fixer.start.Run)
		}
		repaired = r.repo.Commit(t, branch, map[string]string{"input.txt": "fixed\n"}, "Repair the input")
		r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+checkBranch, repaired)
		moveAttestationPull(r, provider, pull, old, repaired)
		fixed := fixer.submit(t, client, report.Facts{Summary: "Repaired the input.", Commit: repaired, Body: "{}", PullRequest: pullResult})
		fixer.worker.endTurn()
		currentTester = takeAttestationTask(r, client, "c", claim.RoleTester, repaired, 0)
		if currentTester.start.Run == firstTester.start.Run {
			t.Fatalf("the repaired head reused tester attempt %s", currentTester.start.Run)
		}
		requireAttestationInputs(t, readTypedPlan(t, client, r.key), currentTester.start.Run,
			[]dispatch.WorkflowInput{{Attempt: fixed.Run, Attests: true}})
	})
	r.step("a-report-for-the-old-head-cannot-complete-the-current-task", func() {
		stale := report.Facts{Summary: "The original head passed.", Commit: old, Verdict: "pass", Body: "{}"}
		_, err := currentTester.send(t, client, stale)
		requireAttestationRefusal(t, err, http.StatusConflict, "RUN_REPORT_CONFLICT", "the run or launch is not current")
		view := readTypedPlan(t, client, r.key)
		if current := attestationAttempt(t, view, currentTester.start.Run); current.Report != nil || current.PassStands {
			t.Fatalf("the refused report changed the current tester attempt: %+v", current)
		}
		requireAttestationGateHeld(t, view)
	})
	r.step("the-current-test-report-opens-review-on-the-repaired-head", func() {
		passed := currentTester.submit(t, client, report.Facts{Summary: "The repaired input passes.", Commit: repaired, Verdict: "pass", Body: "{}"})
		currentTester.worker.endTurn()
		recordAttestationCheck(r, repaired, "pass")
		check := awaitAttestationCheck(r, client, repaired, "yes", "")
		reviewer := takeAttestationTask(r, client, "review", claim.RoleReviewer, repaired, 0)
		view := readTypedPlan(t, client, r.key)
		requireAttestationResult(t, view, "c", passed)
		requireAttestationInputs(t, view, reviewer.start.Run, []dispatch.WorkflowInput{{Attempt: passed.Run, Attests: true}})
		if current := attestationAttempt(t, view, passed.Run); current.CheckSerial != check.Serial {
			t.Fatalf("the tester used check %d, want %d for head %s", current.CheckSerial, check.Serial, repaired)
		}
	})
}
