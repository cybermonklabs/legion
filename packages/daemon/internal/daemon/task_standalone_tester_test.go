package daemon

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

// A tester task that needs no task and names no pull request starts on its own: the daemon starts the
// tester at the repository's revision, and neither Dispatch nor the runtime holds an implementer for it.
func TestAStandaloneTesterStartsWithoutAnImplementer(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	base := r.repo.Head(t, "main")
	artifact := r.document("plan.md", `:::plan_task{#test role="tester" workspace="worktree"}
Check the main revision on its own.
:::
`)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the standalone tester's plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	launched := awaitStandaloneLaunch(r, client, "test")
	requireNoImplementer(r, launched)
	tester := takeAttestationTask(r, client, "test", claim.RoleTester, base, 0)
	view := readTypedPlan(t, client, r.key)
	requireNoImplementer(r, view)
	attempt := attestationAttempt(t, view, tester.start.Run)
	if view.Plan == nil || len(view.Plan.Tasks) != 1 || len(attempt.Inputs) != 0 || len(view.PullRequests) != 0 ||
		tester.placement.PullID != 0 || tester.placement.Revision != base {
		t.Fatalf("the standalone tester acquired an input or a pull request: plan %+v, attempt %+v, placement %+v, pulls %+v",
			view.Plan, attempt, tester.placement, view.PullRequests)
	}
}

// A standalone tester that a later implementation needs fails before that implementation starts. Only
// the tester runs again, once, with its failed report; the implementation starts after the tester's
// pass and receives that report. A later tester of the implementation tests the reported revision, and
// its failure returns the implementation once with that report.
func TestAPrerequisiteTesterRetriesItselfBeforeItsImplementationStarts(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	base := r.repo.Head(t, "main")
	branch := claim.IssueBranch(r.key) + ".work"
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, base)
	provider := attestationProvider(r)
	// Dispatch publishes checks only at the head of a pull request of the issue, so the preflight's
	// revision is also the head of one. The GitHub stand-in refuses a pull with no commit of its own, so
	// this pull is only recorded, at a number the stand-in does not give.
	recordAttestationPull(r, provider, 9001, 9001, r.key+" preflight", claim.IssueBranch(r.key)+".preflight", base, base, time.Now())
	verification := r.document("verification.md", `:::check{#joined-proof when="before_merge" surface="cli" run="check joined inputs" negative_control="A missing prerequisite fails the check."}
The revision passes the independent check.
:::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#preflight role="tester" workspace="worktree"}
Check the prerequisite at the main revision before any implementation.
:::

:::plan_task{#work role="implementer" needs=%[1]q merges="false" workspace="worktree"}
Implement the change once the prerequisite passes.
:::

:::plan_task{#test role="tester" needs=%[2]q attests=%[2]q}
Test the implementation.
:::
`, block+"preflight", block+"work"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the prerequisite plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	preflight := takeAttestationTask(r, client, "preflight", claim.RoleTester, base, 0)
	requireTaskNotStarted(r, readTypedPlan(t, client, r.key), "work")
	failed := preflight.submit(t, client, report.Facts{Summary: "Preflight found the prerequisite missing.", Commit: base, Body: "{}"})
	failedResult := recordAttestationCheck(r, base, "fail")
	awaitAttestationCheck(r, client, base, "no", "fail")
	retried := awaitTaskReturn(r, client, "preflight", failed)
	view := readTypedPlan(t, client, r.key)
	requireTaskNotStarted(r, view, "work")
	if old := attestationAttempt(t, view, failed.Run); old.Decision != "fail" || old.PassStands {
		t.Fatalf("the failed preflight counted as done: %+v", old)
	}
	preflight.worker.endTurn()

	again := takeAttestationTask(r, client, "preflight", claim.RoleTester, base, 0)
	if again.start.Run != retried || again.worker.session != preflight.worker.session || !strings.Contains(again.message, failed.Summary) {
		t.Fatalf("the preflight's retry is not attempt %s in the same session with the failed report: %+v, session %s, prompt %q",
			retried, again.start, again.worker.session, again.message)
	}
	requireTaskNotStarted(r, readTypedPlan(t, client, r.key), "work")
	r.person(http.MethodPost, "/api/v1/results/"+failedResult+"/retract",
		map[string]string{"reason": "The first run lacked the prerequisite the retry added."}, http.StatusCreated, nil)
	recordAttestationCheck(r, base, "pass")
	awaitAttestationCheck(r, client, base, "yes", "")
	passed := again.submit(t, client, report.Facts{Summary: "Preflight passed once the prerequisite was added.", Commit: base, Body: "{}"})
	again.worker.endTurn()

	work := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	view = readTypedPlan(t, client, r.key)
	requireAttestationResult(t, view, "preflight", passed)
	requireAttestationInputs(t, view, work.start.Run, []dispatch.WorkflowInput{{Attempt: passed.Run}})
	if !strings.Contains(work.message, passed.Summary) {
		t.Fatalf("the implementation's prompt lacks the preflight's report %s: %q", passed.ID, work.message)
	}
	head := r.repo.Commit(t, branch, map[string]string{"work.txt": "the change\n"}, "Implement the change")
	_, pull := attestationPull(r, branch, head, base)
	// Until Dispatch publishes the check sets again for the new pull, the preflight's pass reads as
	// waiting, and a report in that window is decided stale.
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the preflight's pass beside the implementation's pull", func() bool {
		view := readTypedPlan(t, client, r.key)
		return attestationAttempt(t, view, passed.Run).PassStands && slices.ContainsFunc(view.Checks, func(set dispatch.WorkflowCheckSet) bool {
			return set.Head == head && set.Current && set.Serial > 0
		})
	})
	implemented := work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
	work.worker.endTurn()
	tester := takeAttestationTask(r, client, "test", claim.RoleTester, head, 0)
	requireAttestationInputs(t, readTypedPlan(t, client, r.key), tester.start.Run, []dispatch.WorkflowInput{{Attempt: implemented.Run, Attests: true}})
	failedTest := tester.submit(t, client, report.Facts{Summary: "The implementation fails its test.", Commit: tester.placement.Revision, Body: "{}"})
	recordAttestationCheck(r, tester.placement.Revision, "fail")
	awaitAttestationCheck(r, client, tester.placement.Revision, "no", "fail")
	fix := awaitTaskReturn(r, client, "work", failedTest)
	view = readTypedPlan(t, client, r.key)
	requireAttestationResult(t, view, "preflight", passed)
	if old := attestationAttempt(t, view, implemented.Run); old.PassStands {
		t.Fatalf("the failed implementation counted as done: %+v", old)
	}
	for task, want := range map[string]int{"preflight": 2, "work": 2, "test": 1} {
		if got := len(taskAttempts(view, task)); got != want {
			t.Fatalf("task %s has %d attempts, want %d: %+v", task, got, want, view.Attempts)
		}
	}
	tester.worker.endTurn()
	fixer := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	if fixer.start.Run != fix || !strings.Contains(fixer.message, failedTest.Summary) {
		t.Fatalf("the implementation's return is not attempt %s with the tester's report: %+v, prompt %q", fix, fixer.start, fixer.message)
	}
}

func TestAStandalonePlannerRetriesBeforeItsImplementationStarts(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	base := r.repo.Head(t, "main")
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#prepare role="planner" workspace="worktree"}
Plan the change.
:::

:::plan_task{#work role="implementer" needs=%[1]q merges="false" workspace="worktree"}
Implement the change after planning passes.
:::

:::plan_task{#check role="reviewer" needs=%[2]q attests=%[2]q}
Review the implementation.
:::
`, block+"prepare", block+"work"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the standalone planner's plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	planner := takeAttestationTask(r, client, "prepare", claim.RolePlanner, base, 0)
	view := readTypedPlan(t, client, r.key)
	requireAttestationInputs(t, view, planner.start.Run, nil)
	requireTaskNotStarted(r, view, "work")
	requireTaskNotStarted(r, view, "check")
	failed := planner.submit(t, client, report.Facts{Summary: "The plan omitted rollback.", Verdict: "fail", Commit: base, Body: "{}"})
	view = readTypedPlan(t, client, r.key)
	if old := attestationAttempt(t, view, failed.Run); old.Decision != "fail" || old.PassStands {
		t.Fatalf("the failed planner counted as done: %+v", old)
	}
	retried := awaitTaskReturn(r, client, "prepare", failed)
	planner.worker.endTurn()

	again := takeAttestationTask(r, client, "prepare", claim.RolePlanner, base, 0)
	if again.start.Run != retried || again.worker.session != planner.worker.session || !strings.Contains(again.message, failed.Summary) {
		t.Fatalf("planner retry = %s in session %s with prompt %q, want attempt %s in session %s with the failed report",
			again.start.Run, again.worker.session, again.message, retried, planner.worker.session)
	}
	view = readTypedPlan(t, client, r.key)
	requireTaskNotStarted(r, view, "work")
	requireTaskNotStarted(r, view, "check")
	passed := again.submit(t, client, report.Facts{Summary: "The revised plan explains rollback.", Verdict: "pass", Commit: base, Body: "{}"})
	again.worker.endTurn()

	work := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	view = readTypedPlan(t, client, r.key)
	requireAttestationResult(t, view, "prepare", passed)
	requireAttestationInputs(t, view, work.start.Run, []dispatch.WorkflowInput{{Attempt: passed.Run}})
	if !strings.Contains(work.message, passed.Summary) {
		t.Fatalf("the implementation's prompt lacks the passing plan: %q", work.message)
	}
	if planners, implementers := taskAttempts(view, "prepare"), taskAttempts(view, "work"); len(planners) != 2 || len(implementers) != 1 {
		t.Fatalf("expected one planner return and one implementation start, got %d planner and %d implementation attempts", len(planners), len(implementers))
	}
	head := r.repo.Commit(t, "planned-work", map[string]string{"work.txt": "planned change\n"}, "Implement the planned change")
	implemented := work.submit(t, client, report.Facts{Summary: "Implemented the planned change.", Commit: head, Body: "{}"})
	work.worker.endTurn()
	check := takeAttestationTask(r, client, "check", claim.RoleReviewer, head, 0)
	requireAttestationInputs(t, readTypedPlan(t, client, r.key), check.start.Run, []dispatch.WorkflowInput{{Attempt: implemented.Run, Attests: true}})
}

func awaitStandaloneLaunch(r *tasksRig, client *dispatch.HTTPClient, task string) dispatch.WorkflowSnapshot {
	r.t.Helper()
	return testwait.Until(r.t, "the confirmed launch of "+task, func() (dispatch.WorkflowSnapshot, bool) {
		r.attach()
		view := readTypedPlan(r.t, client, r.key)
		attempt, found := taskAttemptOf(view, typedPlanSlot(r.t, view, task).Attempt)
		return view, found && slices.ContainsFunc(attempt.Launches, func(l dispatch.WorkflowLaunch) bool {
			return !l.Retired && l.Session != "" && l.Placement != nil
		})
	})
}

func requireNoImplementer(r *tasksRig, view dispatch.WorkflowSnapshot) {
	r.t.Helper()
	for _, attempt := range view.Attempts {
		if attempt.Definition.Role == string(claim.RoleImplementer) || attempt.Definition.Role == "joiner" {
			r.t.Fatalf("Dispatch holds an implementation attempt beside the standalone tester: %+v", attempt)
		}
	}
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Role == claim.RoleImplementer {
			r.t.Fatalf("the daemon started an implementer for the standalone tester: %s %s", call.Method, call.Spec.Claim)
		}
	}
}

func requireTaskNotStarted(r *tasksRig, view dispatch.WorkflowSnapshot, task string) {
	r.t.Helper()
	if slot := typedPlanSlot(r.t, view, task); slot.Ready || slot.LaunchReady || slot.Attempt != "" || len(taskAttempts(view, task)) != 0 {
		r.t.Fatalf("%s started before its prerequisite passed: %+v", task, slot)
	}
}

func taskAttempts(view dispatch.WorkflowSnapshot, task string) []dispatch.WorkflowAttempt {
	var attempts []dispatch.WorkflowAttempt
	for _, attempt := range view.Attempts {
		if attempt.Definition.ID == task {
			attempts = append(attempts, attempt)
		}
	}
	return attempts
}

// awaitTaskReturn waits for the failed report to return its task and answers the one new attempt.
func awaitTaskReturn(r *tasksRig, client *dispatch.HTTPClient, task string, failure report.Receipt) string {
	r.t.Helper()
	var successor string
	testwait.WithinPolling(r.t, stepRecordsWait, testwait.Poll, "the return of "+task+" after report "+failure.ID, func() bool {
		view := readTypedPlan(r.t, client, r.key)
		var returned []dispatch.WorkflowAttempt
		for _, attempt := range view.Attempts {
			if slices.Contains(attempt.Findings, failure.ID) {
				returned = append(returned, attempt)
			}
		}
		if len(returned) == 0 {
			return false
		}
		if len(returned) != 1 || returned[0].Definition.ID != task || returned[0].Report != nil || returned[0].PassStands ||
			typedPlanSlot(r.t, view, task).Attempt != returned[0].ID {
			r.t.Fatalf("report %s did not return %s alone, once: %+v", failure.ID, task, returned)
		}
		previous := attestationAttempt(r.t, view, returned[0].Previous)
		if previous.Definition.ID != task || previous.Report == nil || previous.Report.ID == "" {
			r.t.Fatalf("the return of %s does not follow its reported attempt: %+v", task, previous)
		}
		successor = returned[0].ID
		return true
	})
	return successor
}
