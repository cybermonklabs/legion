//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const returnRoundLinkBound = 15 * time.Second

//nolint:paralleltest // Each part owns its live Dispatch server, daemon and evidence directory.
func TestComposedWorkflowReturnRoundLinksLive(t *testing.T) {
	cases := map[string]func(*testing.T){
		"prerequisite-tester": testReturnPrerequisiteTesterLinks,
		"standalone-planner":  testReturnStandalonePlannerLinks,
	}
	selected := os.Getenv("LEGION_E2E_COMPOSED_CASES")
	if cases[selected] == nil {
		t.Skip("select prerequisite-tester or standalone-planner in LEGION_E2E_COMPOSED_CASES: bazel test " +
			"//packages/daemon/internal/daemon:composed_return_links_prerequisite_tester_test or :composed_return_links_standalone_planner_test")
	}
	t.Run(selected, cases[selected])
}

func testReturnPrerequisiteTesterLinks(t *testing.T) {
	r := newReturnLifecycle(t, "links-prerequisite-tester", true)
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
	r.requireBlocked(view, "work")
	round := r.requireFailureRound(view, "preflight", preflight, failedPreflight)
	r.requireNotStarted(view, "work", claim.RoleImplementer)
	r.requireReturnCount(view, "work", 0)
	r.requireLinkedSuccessor("preflight", preflight, round, 1)
	preflight = r.firstReturn("preflight", preflight, failedPreflight, 1)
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
	r.requireNotDone(r.snapshot("preflight-before-its-pass"), "preflight")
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
	workRound := r.requireFailureRound(view, "work", work, failedTest)
	r.requireLinkedSuccessor("work", work, workRound, 1)
	fix := r.firstReturn("work", work, failedTest, 1)
	view = r.snapshot("implementation-return-after-preflight-passed")
	requireAttestationResult(t, view, "preflight", passedPreflight)
	r.requireReturnCount(view, "preflight", 1)
	r.requireReturnCount(view, "work", 1)
	r.requireNotDone(view, "work")
	r.requirePrompt(fix.start, failedTest.Commit, failedTest.Summary, failedTest.ID)
	r.finish(r.starts, r.reports)
}

func testReturnStandalonePlannerLinks(t *testing.T) {
	r := newReturnLifecycle(t, "links-standalone-planner", false)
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
	view := r.requireDecision(failure, "fail", 0)
	r.requireBlocked(view, "work")
	round := r.requireFailureRound(view, "prepare", planner, failure)
	r.requireLinkedSuccessor("prepare", planner, round, 1)
	retry := r.firstReturn("prepare", planner, failure, 1)
	r.requireNotStarted(r.snapshot("planner-retry-still-running"), "work", claim.RoleImplementer)
	r.requireNotDone(r.snapshot("planner-retry-before-its-pass"), "prepare")
	pass := r.submit(retry, composedWorkerReportInput{
		Facts: report.Facts{Summary: "The revised plan explains the rollback procedure", Verdict: "pass", Commit: r.main, Body: `{}`}})
	r.requireDecision(pass, "pass", 0)
	work := r.start("work", claim.RoleImplementer)
	view = r.snapshot("dependent-work-after-plan-pass")
	requireAttestationInputs(t, view, work.start.Attempt, []dispatch.WorkflowInput{{Attempt: pass.Run}})
	r.requirePrompt(work.start, pass.Summary)
	r.requireReturnCount(view, "prepare", 1)
	r.requireReturnCount(view, "work", 0)
	r.finish(r.starts, r.reports)
}

func (r *returnLifecycle) requireBlocked(view dispatch.WorkflowSnapshot, id string) {
	r.t.Helper()
	if slot := typedPlanSlot(r.t, view, id); slot.Ready || slot.LaunchReady || slot.Attempt != "" || slot.State != "waiting" {
		r.t.Fatalf("%s left its blocked state after its prerequisite failed: state %q, ready %t, launch ready %t, attempt %q",
			id, slot.State, slot.Ready, slot.LaunchReady, slot.Attempt)
	}
}

func (r *returnLifecycle) requireFailureRound(view dispatch.WorkflowSnapshot, id string, failed composedWorker, receipt report.Receipt) string {
	r.t.Helper()
	i := slices.IndexFunc(view.FailureRounds, func(round dispatch.WorkflowFailureRound) bool {
		return !round.Superseded && slices.Equal(round.Failed, []string{failed.start.Attempt}) && slices.Contains(round.Reports, receipt.ID)
	})
	if i < 0 {
		r.t.Fatalf("report %s opened no failure round that names the failed %s attempt %s: %+v", receipt.ID, id, failed.start.Attempt, view.FailureRounds)
	}
	return view.FailureRounds[i].ID
}

func (r *returnLifecycle) requireLinkedSuccessor(id string, prior composedWorker, round string, count int) {
	t := r.t
	t.Helper()
	var view dispatch.WorkflowSnapshot
	var next dispatch.WorkflowAttempt
	testwait.WithinPolling(t, returnRoundLinkBound, testwait.Poll, "the successor of "+id+" attempt "+prior.start.Attempt, func() bool {
		view = r.snapshot("successor-of-" + prior.start.Attempt)
		i := slices.IndexFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.Previous == prior.start.Attempt })
		if i >= 0 {
			next = view.Attempts[i]
		}
		return i >= 0
	})
	if next.FailureRound != round {
		t.Fatalf("the %s successor %s links failure round %q, want %s", id, next.ID, next.FailureRound, round)
	}
	r.requireNotDone(view, id)
	r.requireReturnCount(view, id, count)
}

func (r *returnLifecycle) requireNotDone(view dispatch.WorkflowSnapshot, id string) {
	r.t.Helper()
	if slot := typedPlanSlot(r.t, view, id); slot.State == "done" {
		r.t.Fatalf("the returned %s slot counts as done before its required pass: %+v", id, slot)
	}
}
