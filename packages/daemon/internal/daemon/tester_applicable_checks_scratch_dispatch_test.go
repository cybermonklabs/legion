package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestATesterFailureNamingInputAReturnsOnlyItAtItsBoundCommitAgainstScratchDispatch runs the joined
// tester story that names the first input: the daemon launches the tester on its pull request, the
// pull moves on, and the report that names the launch commit and input a returns only that input.
func TestATesterFailureNamingInputAReturnsOnlyItAtItsBoundCommitAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	testerNamesOneInput(t, "a")
}

// TestATesterFailureNamingInputBReturnsOnlyItAtItsBoundCommitAgainstScratchDispatch runs the same
// story from the same evidence and input order, but the report names input b, so only b returns.
func TestATesterFailureNamingInputBReturnsOnlyItAtItsBoundCommitAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	testerNamesOneInput(t, "b")
}

func testerNamesOneInput(t *testing.T, named string) {
	r, client := newAttestationRig(t, "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s")
	orderAttemptIDs(r, "a", "b")
	branch := claim.IssueBranch(r.key)
	joined, side := branch+".join", branch+".side"
	base := r.repo.Head(t, "main")
	headA := r.repo.Commit(t, branch+".a", map[string]string{"a.txt": "input A\n"}, "Implement A")
	headB := r.repo.Commit(t, branch+".b", map[string]string{"b.txt": "input B\n"}, "Implement B")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+joined, headA)
	h1 := mergeAttestationInput(r, joined, branch+".b")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+side, h1)
	provider, pull := attestationPull(r, joined, h1, base)
	_, sidePull := attestationPull(r, side, h1, base)
	if pull == sidePull {
		t.Fatalf("the joined and side branches share pull #%d", pull)
	}
	verification := r.document("verification.md", fmt.Sprintf(`:::check{#joined-proof when="before_merge" surface="cli" run="check the joined tree" negative_control="Break input A."}
The joined tree works.
:::

:::check{#second-proof when="before_merge" surface="cli" run="check the joined tree again" negative_control="Break input B."}
The joined tree works a second way.
:::

:::check{#side-proof when="before_merge" surface="cli" run="check the side branch" negative_control="Break the side branch." branches=%q}
The side branch works.
:::
`, side))
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	link := "dispatch://" + r.key + "/artifact/plan-md#b-"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false" workspace="worktree"}
Implement input A.
:::

:::plan_task{#b role="implementer" merges="false" workspace="worktree"}
Implement input B.
:::

:::plan_task{#outside role="implementer" merges="false" workspace="worktree"}
Prepare a change the test reads but does not judge.
:::

:::plan_task{#c role="tester" needs=%q attests=%q pull_request=%q}
Check both inputs on the joined pull request and name the input that fails.
:::

:::plan_task{#review role="reviewer" needs=%q attests=%[4]q}
Review the tested head.
:::
`, link+"a "+link+"b "+link+"outside", link+"a "+link+"b", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull), link+"c"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the tester plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	a := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
	b := takeAttestationTask(r, client, "b", claim.RoleImplementer, base, 0)
	outside := takeAttestationTask(r, client, "outside", claim.RoleImplementer, base, 0)
	firstA := a.submit(t, client, report.Facts{Summary: "Implemented A.", Commit: headA, Body: "{}"})
	a.worker.endTurn()
	firstB := b.submit(t, client, report.Facts{Summary: "Implemented B.", Commit: headB, Body: "{}"})
	b.worker.endTurn()
	outsideReport := outside.submit(t, client, report.Facts{Summary: "Prepared the outside change.", Commit: h1, Body: "{}"})
	outside.worker.endTurn()
	inputs := map[string]attestationTask{"a": a, "b": b}
	receipts := map[string]report.Receipt{"a": firstA, "b": firstB}
	kept := "b"
	if named == "b" {
		kept = "a"
	}

	for check, verdict := range map[string]string{"joined-proof": "fail", "second-proof": "fail", "side-proof": "fail"} {
		recordTesterCheck(r, check, h1, verdict)
	}
	awaitTesterChecks(r, client, h1, map[string]string{"joined-proof": "fail", "second-proof": "fail", "side-proof": "fail"})

	tester := takeAttestationTask(r, client, "c", claim.RoleTester, h1, pull)
	if tester.placement.Revision != h1 || tester.placement.PullRequest != pull || !strings.EqualFold(tester.placement.Repository, liveRepo) ||
		tester.saved.Session != tester.worker.session {
		t.Fatalf("the tester launch is not bound to %s at %s on pull #%d in its own session: placement %+v, saved %+v",
			liveRepo, h1, pull, tester.placement, tester.saved)
	}
	requireAttestationInputs(t, readTypedPlan(t, client, r.key), tester.start.Run, []dispatch.WorkflowInput{
		{Attempt: firstA.Run, Attests: true}, {Attempt: firstB.Run, Attests: true}, {Attempt: outsideReport.Run},
	})

	h2 := r.repo.Commit(t, joined, map[string]string{"later.txt": "a push after the launch\n"}, "Push after the launch")
	moveAttestationPull(r, provider, pull, h1, h2)
	recordTesterCheck(r, "joined-proof", h2, "pass")
	recordTesterCheck(r, "second-proof", h2, "pass")
	awaitTesterChecks(r, client, h2, map[string]string{"joined-proof": "pass", "second-proof": "pass"})

	capture := &testerReportCapture{}
	wire := testerCaptureClient(t, r, capture)
	unreported := func(what string) {
		t.Helper()
		view := readTypedPlan(t, client, r.key)
		if attempt := attestationAttempt(t, view, tester.start.Run); attempt.Report != nil || len(view.FailureRounds) != 0 {
			t.Fatalf("the refused report %s left a receipt or a failure round: attempt %+v, rounds %+v", what, attempt, view.FailureRounds)
		}
		requireAttestationResult(t, view, "a", firstA)
		requireAttestationResult(t, view, "b", firstB)
		requireAttestationResult(t, view, "outside", outsideReport)
	}
	_, err := tester.send(t, wire, report.Facts{Summary: "Judged the moved head.", Commit: h2, Verdict: "fail", FailedTasks: []string{named}, Body: "{}"})
	requireAttestationRefusal(t, err, http.StatusConflict, "RUN_REPORT_CONFLICT", "this launch is bound to commit "+h1)
	unreported("at the moved head")
	_, err = tester.send(t, wire, report.Facts{Summary: "Failed the outside change.", Commit: h1, Verdict: "fail", FailedTasks: []string{"outside"}, Body: "{}"})
	requireAttestationRefusal(t, err, http.StatusBadRequest, "RUN_REPORT_INPUT", "does not attest")
	unreported("that names the outside task")

	facts := report.Facts{Summary: "Input " + named + " breaks the joined tree.", Commit: h1, Verdict: "fail", FailedTasks: []string{named}, Body: "{}"}
	failure := tester.submit(t, wire, facts)
	sent := capture.last(t)
	if sent["commit"] != h1 || !slices.Equal(testerStrings(sent["failed_tasks"]), []string{named}) ||
		sent["session"] != tester.saved.Session || sent["binding_id"] != tester.start.BindingID || sent["verdict"] != "fail" {
		t.Fatalf("the report on the wire = %v, want commit %s, failed_tasks [%s], session %s and binding %s",
			sent, h1, named, tester.saved.Session, tester.start.BindingID)
	}
	if failure.Commit != h1 || failure.Run != tester.start.Run {
		t.Fatalf("the receipt %+v does not hold the tester's commit %s", failure, h1)
	}

	decided := awaitTesterDecision(t, client, r.key, tester.start.Run)
	checked := attestationAttempt(t, decided, tester.start.Run)
	if checked.Decision != "fail" || checked.TestedCommit != h1 {
		t.Fatalf("the tester's report naming %s was decided %s at %q, want fail at the commit it names", h1, checked.Decision, checked.TestedCommit)
	}
	if !slices.Equal(checked.ChecksNotPassed, []string{"joined-proof", "second-proof"}) {
		t.Fatalf("the tester's failure names checks %v, want exactly joined-proof and second-proof", checked.ChecksNotPassed)
	}

	var returned dispatch.WorkflowSnapshot
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		returned = readTypedPlan(t, client, r.key)
		return typedPlanSlot(t, returned, named).Attempt != receipts[named].Run || typedPlanSlot(t, returned, kept).Attempt != receipts[kept].Run
	}) {
		t.Fatalf("the failure returned no input: %s holds %s, %s holds %s, rounds %+v", named,
			typedPlanSlot(t, returned, named).Attempt, kept, typedPlanSlot(t, returned, kept).Attempt, returned.FailureRounds)
	}
	var rounds int
	var failed, members []string
	err = provider.QueryRow(t.Context(), `select
		(select count(*) from workflow_task_failure_rounds where issue_key = $1),
		failed::text[], members::text[] from workflow_task_failure_rounds
		where issue_key = $1 and $2::uuid = any(reports)`, r.key, failure.ID).Scan(&rounds, &failed, &members)
	if err != nil || rounds != 1 || !slices.Equal(failed, []string{receipts[named].Run}) || !slices.Contains(members, tester.start.Run) {
		t.Fatalf("the failure round fails %v with members %v (%d rounds, %v), want only input %s attempt %s",
			failed, members, rounds, err, named, receipts[named].Run)
	}
	repair := typedPlanSlot(t, returned, named).Attempt
	if successor := attestationAttempt(t, returned, repair); repair == receipts[named].Run || successor.Previous != receipts[named].Run ||
		!slices.Contains(successor.Findings, failure.ID) {
		t.Fatalf("input %s did not return with the tester's finding %s: slot attempt %s, successor %+v", named, failure.ID, repair, successor)
	}
	requireAttestationResult(t, returned, kept, receipts[kept])
	requireAttestationResult(t, returned, "outside", outsideReport)
	if attempt := attestationAttempt(t, returned, outsideReport.Run); attempt.Decision != attestationAttempt(t, decided, outsideReport.Run).Decision ||
		len(taskAttempts(returned, "outside")) != 1 {
		t.Fatalf("the outside task changed after the tester's failure: %+v", attempt)
	}
	requireAttestationGateHeld(t, returned)

	tester.worker.endTurn()
	fixer := takeAttestationTask(r, client, named, claim.RoleImplementer, base, 0)
	if fixer.start.Run != repair || fixer.worker.token != inputs[named].worker.token || fixer.worker.session != inputs[named].worker.session {
		t.Fatalf("input %s did not resume its own session on attempt %s: first %+v, fix %+v", named, repair, inputs[named].saved, fixer.saved)
	}
	for _, part := range []string{failure.ID, "at revision " + h1, facts.Summary, "`joined-proof`, `second-proof`."} {
		if !strings.Contains(fixer.message, part) {
			t.Fatalf("the returned input's assignment lacks %q: %q", part, fixer.message)
		}
	}
	for _, other := range []attestationTask{inputs[kept], outside} {
		if len(other.worker.prompts) != 0 {
			t.Fatalf("the failure reached a worker it does not return: %s holds %d prompts", other.worker.token, len(other.worker.prompts))
		}
	}
}

// TestATesterPassStandsOnTheApplicableChecksOfItsCompletionHeadAgainstScratchDispatch runs one joined
// tester story whose report names no commit: the pull moves before the report and again after it,
// and only the checks that apply to the pull at the moment of the report decide it.
func TestATesterPassStandsOnTheApplicableChecksOfItsCompletionHeadAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t, "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s")
	provider := attestationProvider(r)
	if _, err := provider.Exec(t.Context(), `insert into ci_lane_controls
		(generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
		values (1, 'activate', 'event-fixture', 'event-fixture', now() - interval '1 hour', 0, 0, 'lane-control:1:event-fixture', '{}', true, now())`); err != nil {
		t.Fatalf("activate the scratch CI event record: %v", err)
	}
	branch := claim.IssueBranch(r.key)
	joined, side := branch+".join", branch+".side"
	base := r.repo.Head(t, "main")
	h1 := r.repo.Commit(t, joined, map[string]string{"work.txt": "first version\n"}, "Implement the work")
	_, pull := attestationPull(r, joined, h1, base)
	verification := r.document("verification.md", fmt.Sprintf(`:::check{#joined-proof when="before_merge" surface="cli" run="check the work" negative_control="Break the work."}
The work holds.
:::

:::check{#side-proof when="before_merge" surface="cli" run="check the side branch" negative_control="Break the side branch." branches=%q}
The side branch holds.
:::

:::check{#build when="before_merge" surface="cli" negative_control="A broken build fails." ci_check="build"}
The change builds.
:::
`, side))
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	link := "dispatch://" + r.key + "/artifact/plan-md#b-"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#work role="implementer" merges="false" workspace="worktree"}
Implement the work.
:::

:::plan_task{#c role="tester" needs=%q attests=%[1]q pull_request=%q}
Test the work on its pull request.
:::

:::plan_task{#review role="reviewer" needs=%q attests=%[3]q}
Review the tested head.
:::
`, link+"work", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull), link+"c"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the tester plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	work := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	first := work.submit(t, client, report.Facts{Summary: "Implemented the work.", Commit: h1, Body: "{}"})
	work.worker.endTurn()
	recordTesterCheck(r, "joined-proof", h1, "fail")
	awaitTesterChecks(r, client, h1, map[string]string{"joined-proof": "fail"})
	tester := takeAttestationTask(r, client, "c", claim.RoleTester, h1, pull)
	if tester.placement.Revision != h1 || tester.placement.PullRequest != pull || tester.saved.Session != tester.worker.session {
		t.Fatalf("the tester launch is not bound to %s on pull #%d in its own session: placement %+v, saved %+v", h1, pull, tester.placement, tester.saved)
	}
	requireAttestationInputs(t, readTypedPlan(t, client, r.key), tester.start.Run, []dispatch.WorkflowInput{{Attempt: first.Run, Attests: true}})

	h2 := r.repo.Commit(t, joined, map[string]string{"work.txt": "second version\n"}, "Push after the launch")
	moveAttestationPull(r, provider, pull, h1, h2)
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+side, h2)
	if _, sidePull := attestationPull(r, side, h2, base); sidePull == pull {
		t.Fatalf("the side branch shares pull #%d", pull)
	}
	recordTesterCheck(r, "joined-proof", h2, "pass")
	recordTesterCheck(r, "side-proof", h2, "fail")
	recordRetroCI(t, provider, r.key, h2, joined, 1, "failure")
	atH2 := awaitTesterChecks(r, client, h2, map[string]string{"joined-proof": "pass", "side-proof": "fail", "build": "fail"})
	if !slices.ContainsFunc(atH2.Checks, func(check dispatch.WorkflowCheck) bool { return check.ID == "build" && check.CI != "" }) {
		t.Fatalf("the failed build at %s is not a CI row: %+v", h2, atH2.Checks)
	}

	capture := &testerReportCapture{}
	wire := testerCaptureClient(t, r, capture)
	receipt := tester.submit(t, wire, report.Facts{Summary: "Ran the checks on the pull request.", Body: "{}"})
	if sent := capture.last(t); sent["commit"] != nil || receipt.Commit != "" {
		t.Fatalf("the report named a commit: wire %v, receipt %+v", sent, receipt)
	}
	decided := awaitTesterDecision(t, client, r.key, tester.start.Run)
	checked := attestationAttempt(t, decided, tester.start.Run)
	if checked.TestedCommit != h2 {
		t.Fatalf("the report without a commit was judged at %q, want %s, the pull's head when it arrived", checked.TestedCommit, h2)
	}
	if checked.Decision != "pass" || !checked.PassStands || len(checked.ChecksNotPassed) != 0 {
		t.Fatalf("the report at %s was decided %s naming %v (stands %t), want a pass on the pull's own non-CI checks",
			h2, checked.Decision, checked.ChecksNotPassed, checked.PassStands)
	}
	if len(decided.FailureRounds) != 0 || typedPlanSlot(t, decided, "work").Attempt != first.Run {
		t.Fatalf("the pass moved the work or opened a round: work %s, rounds %+v", typedPlanSlot(t, decided, "work").Attempt, decided.FailureRounds)
	}
	tester.worker.endTurn()
	review := takeAttestationTask(r, client, "review", claim.RoleReviewer, "", 0)
	requireAttestationInputs(t, readTypedPlan(t, client, r.key), review.start.Run, []dispatch.WorkflowInput{{Attempt: tester.start.Run, Attests: true}})
	launched := launchesOfToken(r.rt, review.worker.token)
	if launched != 1 {
		t.Fatalf("the reviewer started %d processes after the pass, want one", launched)
	}

	h3 := r.repo.Commit(t, joined, map[string]string{"work.txt": "third version\n"}, "Push after the report")
	moveAttestationPull(r, provider, pull, h2, h3)
	recordTesterCheck(r, "joined-proof", h3, "fail")
	awaitTesterChecks(r, client, h3, map[string]string{"joined-proof": "fail"})
	after := readTypedPlan(t, client, r.key)
	if still := attestationAttempt(t, after, tester.start.Run); still.Decision != "pass" || still.TestedCommit != h2 || !still.PassStands ||
		len(after.FailureRounds) != 0 || typedPlanSlot(t, after, "work").Attempt != first.Run {
		t.Fatalf("a push after the report moved its decision: %s at %q (stands %t), rounds %+v, work %s",
			still.Decision, still.TestedCommit, still.PassStands, after.FailureRounds, typedPlanSlot(t, after, "work").Attempt)
	}
	if got := launchesOfToken(r.rt, review.worker.token); got != launched || typedPlanSlot(t, after, "review").Attempt != review.start.Run {
		t.Fatalf("the later push restarted the reviewer: %d processes, attempt %s (was %s)", got, typedPlanSlot(t, after, "review").Attempt, review.start.Run)
	}
}

// TestTheDefaultTesterPassesOnAnEmptyCheckSetAgainstScratchDispatch runs the default plan's tester on a
// revision whose published check set holds no check, and its pass releases acceptance.
func TestTheDefaultTesterPassesOnAnEmptyCheckSetAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		r.holdArchitectPrompt = func(p shimwire.Prompt) bool {
			line, _, _ := strings.Cut(p.Message, "\n")
			return strings.HasPrefix(line, "Work on task ") && strings.HasSuffix(line, " of "+r.key+" as acceptance.")
		}
	})
	base := r.repo.Head(t, "main")
	approveTypedPlan(r)
	planned := takeAttestationTask(r, client, "planner", claim.RolePlanner, "", 0)
	if selected := readTypedPlan(t, client, r.key); selected.Plan == nil || selected.Plan.Source != "default" {
		t.Fatalf("the planner did not start on the default plan: %+v", selected.Plan)
	}
	planned.submit(t, client, report.Facts{Summary: "Planned the change.", Body: "{}"})
	planned.worker.endTurn()
	work := takeAttestationTask(r, client, "implementer", claim.RoleImplementer, "", 0)
	head := r.repo.Commit(t, "default-work", map[string]string{"work.txt": "the change\n"}, "Implement the change")
	_, pull := attestationPull(r, "default-work", head, base)
	implemented := work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
	work.worker.endTurn()

	tested := takeAttestationTask(r, client, "tester", claim.RoleTester, head, 0)
	if tested.placement.Revision != head || tested.saved.Session != tested.worker.session {
		t.Fatalf("the default tester is not bound to %s in its own session: placement %+v, saved %+v", head, tested.placement, tested.saved)
	}
	requireAttestationInputs(t, readTypedPlan(t, client, r.key), tested.start.Run, []dispatch.WorkflowInput{{Attempt: implemented.Run, Attests: true}})
	reviewed := takeAttestationTask(r, client, "reviewer", claim.RoleReviewer, head, pull)
	var empty dispatch.WorkflowCheckSet
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		for _, set := range readTypedPlan(t, client, r.key).Checks {
			if set.Repository == liveRepo && set.Head == head && set.Current && set.Serial > 0 {
				empty = set
				return true
			}
		}
		return false
	}) || len(empty.Checks) != 0 {
		t.Fatalf("Dispatch published no current empty check set at %s: %+v", head, empty)
	}
	testPass := tested.submit(t, client, report.Facts{Summary: "Tested the change.", Commit: head, Verdict: "pass", Body: "{}"})
	tested.worker.endTurn()
	decided := awaitTesterDecision(t, client, r.key, tested.start.Run)
	if checked := attestationAttempt(t, decided, tested.start.Run); checked.Decision != "pass" || !checked.PassStands || checked.TestedCommit != head {
		t.Fatalf("the default tester on an empty check set was decided %s at %q (stands %t), want a pass at %s",
			checked.Decision, checked.TestedCommit, checked.PassStands, head)
	}
	reviewPass := reviewed.submit(t, client, report.Facts{Summary: "Reviewed the change.", Commit: head, Verdict: "pass", Body: "{}"})
	reviewed.worker.endTurn()
	accept := takeAttestationTask(r, client, "acceptance", "acceptance", "", 0)
	requireAttestationInputs(t, readTypedPlan(t, client, r.key), accept.start.Run, []dispatch.WorkflowInput{{Attempt: testPass.Run}, {Attempt: reviewPass.Run}})
}

func awaitTesterDecision(t *testing.T, client *dispatch.HTTPClient, issue, run string) dispatch.WorkflowSnapshot {
	t.Helper()
	var view dispatch.WorkflowSnapshot
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		view = readTypedPlan(t, client, issue)
		decision := attestationAttempt(t, view, run).Decision
		return decision == "pass" || decision == "fail"
	}) {
		attempt := attestationAttempt(t, view, run)
		t.Fatalf("the tester's report stayed %q at %q with checks %+v", attempt.Decision, attempt.TestedCommit, view.Checks)
	}
	return view
}

func recordTesterCheck(r *tasksRig, check, head, verdict string) {
	r.t.Helper()
	var recorded struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]string{
		"check": check, "verdict": verdict, "commit": head, "surface": "cli", "run": "run " + check,
		"observed": check + " reported " + verdict + ".", "negative_control": "Break what " + check + " covers.",
	}, http.StatusCreated, &recorded)
	if recorded.Result.ID == "" {
		r.t.Fatalf("Dispatch named no result for %s %s at %s", check, verdict, head)
	}
}

func awaitTesterChecks(r *tasksRig, client *dispatch.HTTPClient, head string, want map[string]string) dispatch.WorkflowCheckSet {
	r.t.Helper()
	var observed dispatch.WorkflowCheckSet
	testwait.WithinPolling(r.t, stepRecordsWait, testwait.Poll, fmt.Sprintf("checks %v at %s", want, head), func() bool {
		for _, set := range readTypedPlan(r.t, client, r.key).Checks {
			if set.Repository != liveRepo || set.Head != head || !set.Current || set.Serial == 0 {
				continue
			}
			matched := 0
			for _, check := range set.Checks {
				verdict, listed := want[check.ID]
				if listed && check.Cursor > 0 && (verdict == "pass" && check.State == "yes" || verdict == "fail" && check.State == "no" && check.Reason == "fail") {
					matched++
				}
			}
			if matched == len(want) {
				observed = set
				return true
			}
		}
		return false
	})
	return observed
}

type testerReportCapture struct {
	next http.RoundTripper
	mu   sync.Mutex
	sent [][]byte
}

func (c *testerReportCapture) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPut && strings.HasSuffix(req.URL.Path, "/reports") && req.Body != nil {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		req = req.Clone(req.Context())
		req.Body = io.NopCloser(bytes.NewReader(body))
		c.mu.Lock()
		c.sent = append(c.sent, body)
		c.mu.Unlock()
	}
	return c.next.RoundTrip(req)
}

func (c *testerReportCapture) last(t *testing.T) map[string]any {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.sent) == 0 {
		t.Fatal("the client sent no report")
	}
	var body map[string]any
	if err := json.Unmarshal(c.sent[len(c.sent)-1], &body); err != nil {
		t.Fatalf("decode the report on the wire %q: %v", c.sent[len(c.sent)-1], err)
	}
	return body
}

func testerCaptureClient(t *testing.T, r *tasksRig, capture *testerReportCapture) *dispatch.HTTPClient {
	t.Helper()
	cfg := r.cfg
	cfg.DispatchTokenBroker = true
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(t.Context(), cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the capturing client to scratch Dispatch: %v", err)
	}
	capture.next = transport
	return daemonDispatchClient(cfg, capture, "")
}

func testerStrings(value any) []string {
	items, _ := value.([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		text, _ := item.(string)
		out = append(out, text)
	}
	return out
}
