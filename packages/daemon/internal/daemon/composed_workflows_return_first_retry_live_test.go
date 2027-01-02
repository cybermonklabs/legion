//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const returnFirstRetryBound = 10 * time.Second

//nolint:paralleltest // Each part owns its live Dispatch server, daemon and evidence directory.
func TestComposedWorkflowReturnFirstRetryLive(t *testing.T) {
	cases := map[string]func(*testing.T){
		"prerequisite-tester-retry": testReturnPrerequisiteTesterRetry,
		"standalone-planner-retry":  testReturnStandalonePlannerRetry,
	}
	selected := os.Getenv("LEGION_E2E_COMPOSED_CASES")
	if cases[selected] == nil {
		t.Skip("select prerequisite-tester-retry or standalone-planner-retry in LEGION_E2E_COMPOSED_CASES: bazel test " +
			"//packages/daemon/internal/daemon:composed_return_prerequisite_tester_retry_test or :composed_return_standalone_planner_retry_test")
	}
	t.Run(selected, cases[selected])
}

func testReturnPrerequisiteTesterRetry(t *testing.T) {
	r := newReturnLifecycle(t, "prerequisite-tester-retry", true)
	task := composedTaskAs("preflight", "tester")
	task["workspace"] = "worktree"
	r.selectTasks(task, composedOutsideTask("work", "preflight"), returnLifecycleAttester("test", "tester", "work"))
	preflight := r.startSelected("preflight", claim.RoleTester, true)
	before := r.snapshot("preflight-before-failure")
	r.requireNotStarted(before, "work", claim.RoleImplementer)
	r.requireNotStarted(before, "test", claim.RoleTester)
	if attempt := attestationAttempt(t, before, preflight.start.Attempt); len(attempt.Inputs) != 0 || len(before.PullRequests) != 0 {
		t.Fatalf("the prerequisite tester did not start as standalone work: %+v", attempt)
	}
	revision := r.requireStandaloneCheckout(preflight)
	failedPreflight := r.submit(preflight, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "Preflight failed before any implementation", Commit: revision, Body: `{"finding":"Prerequisite missing"}`}})
	failedResult := r.writeCheck(revision, "fail")
	serial := r.requireCheck(revision, "no", "fail")
	view := r.requireDecision(failedPreflight, "fail", serial)
	r.requireNotStarted(view, "work", claim.RoleImplementer)
	r.requireReturnCount(view, "work", 0)
	preflight = r.returnWithin(returnFirstRetryBound, "preflight", preflight, failedPreflight, 1)
	r.requireNotStarted(r.snapshot("preflight-retry-before-pass"), "work", claim.RoleImplementer)
	revision = r.requireStandaloneCheckout(preflight)
	passedResult := r.writeCheck(revision, "pass")
	if passedResult == failedResult {
		t.Fatalf("opposite ordinary results share the same identity %s", passedResult)
	}
	r.requireCheck(revision, "unknown", "pass_and_fail")
	status, answer := dispatchAnswerAs(t, r.board.base, http.MethodPost, "/api/v1/results/"+failedResult+"/retract", map[string]string{
		"reason": "The first run used an invalid preflight setup. The corrected setup tests the same checkout.",
	}, asPerson)
	var retraction struct {
		ResultID string `json:"result_id"`
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &retraction) != nil || retraction.ResultID != failedResult {
		t.Fatalf("retract the incorrect preflight result %s: HTTP %d %s", failedResult, status, answer)
	}
	composedCapture(t, r.name+"-retracted-"+failedResult+".json", json.RawMessage(answer))
	serial = r.requireCheck(revision, "yes", "")
	passedPreflight := r.submit(preflight, composedWorkerReportInput{
		Facts: report.Facts{Summary: "Preflight fixed the missing prerequisite", Commit: revision, Body: `{}`}})
	r.requireDecision(passedPreflight, "pass", serial)

	work := r.start("work", claim.RoleImplementer)
	requireAttestationInputs(t, r.snapshot("work-after-preflight"), work.start.Attempt, []dispatch.WorkflowInput{{Attempt: passedPreflight.Run}})
	r.requirePrompt(work.start, passedPreflight.Summary)
	pull := r.openPull()
	implemented := r.workReport(work, pull, "Implement the change after preflight", true)
	awaitComposedPullIntake(t, r.composedOutside, pull, swapPullIdentity(t, pull), r.snapshots, true)
	tester := r.start("test", claim.RoleTester, preflight.start.Claim)
	r.requireChecker(tester, implemented, pull)
	failedTest := r.submit(tester, composedWorkerReportInput{
		Facts: report.Facts{Summary: "The implementation fails its own test", Commit: pull.head, Body: `{"finding":"Incorrect new behavior"}`}})
	serial = r.recordCheck(pull.head, "fail")
	view = r.requireDecision(failedTest, "fail", serial)
	r.requireReturnCount(view, "test", 0)
	fix := r.returnWithin(returnFirstRetryBound, "work", work, failedTest, 1)
	view = r.snapshot("implementation-return-after-preflight-passed")
	requireAttestationResult(t, view, "preflight", passedPreflight)
	r.requireReturnCount(view, "preflight", 1)
	r.requireReturnCount(view, "work", 1)
	r.requirePrompt(fix.start, failedTest.Commit, failedTest.Summary, failedTest.ID)
	r.finish(r.starts, r.reports)
}

func testReturnStandalonePlannerRetry(t *testing.T) {
	r := newReturnLifecycle(t, "standalone-planner-retry", false)
	r.selectTasks(composedTaskAs("prepare", "planner"), composedOutsideTask("work", "prepare"), returnLifecycleAttester("review", "reviewer", "work"))
	planner := r.startSelected("prepare", claim.RolePlanner, false)
	before := r.snapshot("before-planner-failure")
	r.requireNotStarted(before, "work", claim.RoleImplementer)
	r.requireNotStarted(before, "review", claim.RoleReviewer)
	if a := attestationAttempt(t, before, planner.start.Attempt); len(a.Inputs) != 0 {
		t.Fatalf("standalone planner has inputs: %+v", a.Inputs)
	}
	r.requirePrompt(planner.start)
	failure := r.submit(planner, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "The plan omitted the rollback procedure", Verdict: "fail", Commit: r.main, Body: `{"finding":"Rollback procedure missing"}`}})
	r.requireDecision(failure, "fail", 0)
	retry := r.returnWithin(returnFirstRetryBound, "prepare", planner, failure, 1)
	r.requireNotStarted(r.snapshot("planner-retry-still-running"), "work", claim.RoleImplementer)
	pass := r.submit(retry, composedWorkerReportInput{
		Facts: report.Facts{Summary: "The revised plan explains the rollback procedure", Verdict: "pass", Commit: r.main, Body: `{}`}})
	r.requireDecision(pass, "pass", 0)
	work := r.start("work", claim.RoleImplementer)
	view := r.snapshot("dependent-work-after-plan-pass")
	requireAttestationInputs(t, view, work.start.Attempt, []dispatch.WorkflowInput{{Attempt: pass.Run}})
	r.requirePrompt(work.start, pass.Summary)
	r.requireReturnCount(view, "prepare", 1)
	r.requireReturnCount(view, "work", 0)
	r.finish(r.starts, r.reports)
}
