package daemon

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestWorkingTasksThatSkipMergeCloseOnTheIssuesChecks(t *testing.T) {
	t.Parallel()
	r, checks := newEarlyMergeRig(t, claim.RoleTester)
	const checkID = "on-main"
	r.document("verification.md", `:::check{#on-main when="default_branch" surface="cli" run="check main"}
The service on main answers requests.
:::
`)
	artifact := r.document("plan.md", `:::plan_task{#a steps="implementer tester" merges="false"}
Write a.txt on its task branch.
:::

:::plan_task{#b steps="implementer reviewer" merges="false"}
Write b.txt on its task branch.
:::
`)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan = %d %s, want 200", status, body)
	}
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	main := r.repo.Head(t, "main")
	for _, task := range []string{"a", "b"} {
		start := starts[task]
		step, _ := taskStepOf(start.prompt)
		if want := claim.TaskBranch(r.key, task); step.branch != want {
			t.Fatalf("task %s's implementation uses branch %q, want %q", task, step.branch, want)
		}
		file := task + ".txt"
		if err := os.WriteFile(filepath.Join(r.local(r.key, step.dir), file), []byte("work of "+task+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		r.inPod(step.dir, "add", "--", file)
		r.inPod(step.dir, "commit", "--quiet", "-m", r.key+": implement "+task)
		r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
		head := r.inPod(step.dir, "rev-parse", "HEAD")
		if got := r.repo.Head(t, step.branch); got != head || got == main {
			t.Fatalf("task %s's pushed head is %s, want the new commit %s, not main %s", task, got, head, main)
		}
		implemented := api.HandoffCompleteRequest{
			Summary: "Implemented " + task, Commit: main, Report: r.report(start.agent.session, "implement"),
		}
		if status, body := r.complete(start.agent, implemented); status != http.StatusConflict || !strings.Contains(body, "HANDOFF_BRANCH_HEAD") {
			t.Fatalf("implementation handoff for %s at the old base = %d %s, want 409 HANDOFF_BRANCH_HEAD", task, status, body)
		}
		implemented.Commit = head
		if status, body := r.complete(start.agent, implemented); status != http.StatusOK {
			t.Fatalf("implementation handoff for %s without a pull request = %d %s, want 200", task, status, body)
		}
		start.agent.endTurn()
		if task == "a" {
			tester, testingStep := r.stepWhere("tester of "+task, func(s taskStep) bool {
				return s.task == task && s.phase == string(phase.Testing)
			})
			r.test(tester, testingStep)
			continue
		}
		reviewer, reviewStep := r.stepWhere("reviewer of "+task, func(s taskStep) bool {
			return s.task == task && s.phase == string(phase.Reviewing)
		})
		if reviewer.role != claim.RoleReviewer || reviewStep.branch != step.branch {
			t.Fatalf("review of %s went to %s on %q, want reviewer on %q", task, reviewer.role, reviewStep.branch, step.branch)
		}
		reviewed := api.HandoffCompleteRequest{
			Summary: "Reviewed the branch", Commit: head, Report: r.report(reviewer.session, "review"),
		}
		if status, body := r.complete(reviewer, reviewed); status != http.StatusBadRequest || !strings.Contains(body, "REVIEWER_VERDICT_REQUIRED") {
			t.Fatalf("branch review of %s without a verdict = %d %s, want 400 REVIEWER_VERDICT_REQUIRED", task, status, body)
		}
		reviewed.Verdict = "pass"
		if status, body := r.complete(reviewer, reviewed); status != http.StatusOK {
			t.Fatalf("review of %s without a pull request = %d %s, want 200", task, status, body)
		}
		reviewer.endTurn()
	}

	r.waitPhase(phase.Verifying)
	if states := r.taskStates(); states["a"] != record.TaskDone || states["b"] != record.TaskDone {
		t.Fatalf("tasks while verifying: %v, want both done", states)
	}
	checks.awaitCloseReadApplied(r.key, "the unpassed check before posting its result", time.Time{}, func(read doneByChecksRead) error {
		if block, ok := read.check(checkID); !ok || block.PassStands.Answer != "no" || block.PassStands.Reason != "no_result" {
			return fmt.Errorf("%s has answer %+v (present: %t), want no result", checkID, block.PassStands, ok)
		}
		return nil
	})
	if at := r.issue(r.key).Phase; at != phase.Verifying {
		t.Fatalf("issue is in %s after reading the check without a pass, want verifying", at)
	}
	var posted struct {
		Result struct{ ID string } `json:"result"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]any{
		"check": checkID, "verdict": "pass", "commit": main, "surface": "cli", "run": "check main",
		"observed": "the service on main answered requests", "negative_control": "the check failed against a stopped service",
	}, http.StatusCreated, &posted)
	if posted.Result.ID == "" {
		t.Fatal("Dispatch recorded no check result")
	}
	checks.awaitResultFact(posted.Result.ID)
	r.waitPhase(phase.Done)

	issue := recordOf(t, r.st.Pool(), r.records, r.key)
	if issue.Merge.Merged() || issue.ClosedOnChecksAt == nil || r.repo.Head(t, "main") != main {
		t.Errorf("issue closed at %v with merge %+v and main at %s, want a close on checks and main unchanged at %s",
			issue.ClosedOnChecksAt, issue.Merge, r.repo.Head(t, "main"), main)
	}
	if pulls := r.repo.PullRequests(); len(pulls) != 0 {
		t.Errorf("GitHub has pull requests %+v, want none", pulls)
	}
	if launches := r.launchesOfRole(claim.RoleMerger); len(launches) != 0 {
		t.Errorf("merger launches %v, want none", launches)
	}
	for _, start := range r.stepStarts() {
		if strings.Contains(start, " retro ") || strings.Contains(start, " merge ") {
			t.Errorf("started %s, want neither retro nor merge", start)
		}
	}
	if r.checkOpened() {
		t.Error("opened a production check without a merge")
	}
}

func TestACustomReviewerCompletesAtThePushedHeadWithoutAPullRequest(t *testing.T) {
	t.Parallel()
	const task = "a"
	r := newTasksRig(t, false, stepOrderModel)
	registerOrderedPlan(r, stepOrderCoder+`:::plan_role{#critic type="review" model="`+stepOrderModel+`"}
Review the task's work.
:::

:::plan_task{#a steps="coder critic acceptance:owner" merges="false"}
Write a.txt on the task branch.
:::
`)
	r.openGate(phase.Step)
	coder, step := expectOrderedStep(r, task, 1, phase.Step)
	branch := claim.TaskBranch(r.key, task)
	if coder.role != "coder" || step.branch != branch || step.dir == "" {
		t.Fatalf("implementation went to %s on %q in %q, want coder on %q in its working copy", coder.role, step.branch, step.dir, branch)
	}
	base := r.repo.Head(t, "main")
	if err := os.WriteFile(filepath.Join(r.local(r.key, step.dir), "a.txt"), []byte("the coder's work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.inPod(step.dir, "add", "--", "a.txt")
	r.inPod(step.dir, "commit", "--quiet", "-m", "Implement task a")
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+branch)
	head := r.inPod(step.dir, "rev-parse", "HEAD")
	if got := r.repo.Head(t, branch); got != head || head == base {
		t.Fatalf("pushed branch = %s, want the implementation commit %s, not the base %s", got, head, base)
	}
	if status, body := r.complete(coder, api.HandoffCompleteRequest{
		Summary: "Implemented task a", Commit: head, Verdict: "pass",
	}); status != http.StatusOK {
		t.Fatalf("coder completion without a pull request = %d %s, want 200", status, body)
	}
	coder.endTurn()

	critic, review := expectOrderedStep(r, task, 2, phase.Step)
	if critic.role != "critic" || review.branch != branch {
		t.Fatalf("review went to %s on %q, want critic on %q", critic.role, review.branch, branch)
	}
	spec := lastLaunch(t, r.rt, critic.token)
	if spec.BootToken != critic.bootToken {
		t.Fatal("the delivered review did not reach the process from the recorded launch")
	}
	if spec.ReviewHead != head || spec.ReviewBase != base {
		t.Fatalf("critic launched at %q..%q, want pushed branch review %q..%q", spec.ReviewBase, spec.ReviewHead, base, head)
	}

	pass := api.HandoffCompleteRequest{Summary: "Reviewed task a", Commit: head}
	if status, body := r.complete(critic, pass); status != http.StatusBadRequest || !strings.Contains(body, "STEP_VERDICT_REQUIRED") {
		t.Fatalf("critic completion without a verdict = %d %s, want 400 STEP_VERDICT_REQUIRED", status, body)
	}
	pass.Verdict = "pass"
	pass.Commit = base
	if status, body := r.complete(critic, pass); status != http.StatusConflict || !strings.Contains(body, "ATTESTATION_OLD_HEAD") {
		t.Fatalf("critic completion at the base while the launched head is still current = %d %s, want 409 ATTESTATION_OLD_HEAD", status, body)
	}
	moved := r.repo.Commit(t, branch, map[string]string{"a.txt": "changed after launch\n"}, "Move the reviewed branch")
	if moved == head {
		t.Fatal("the pushed branch did not move")
	}
	pass.Commit = moved
	if status, body := r.complete(critic, pass); status != http.StatusConflict ||
		!strings.Contains(body, "ATTESTATION_OLD_HEAD") || !strings.Contains(body, "End this turn without completing") {
		t.Fatalf("critic completion at the pushed but unlaunched head = %d %s, want 409 ATTESTATION_OLD_HEAD with relaunch guidance", status, body)
	}
	pass.Commit = head
	if status, body := r.complete(critic, pass); status != http.StatusConflict ||
		!strings.Contains(body, "ATTESTATION_OLD_HEAD") || !strings.Contains(body, "End this turn without completing") {
		t.Fatalf("critic completion at the launch head after the branch moved = %d %s, want 409 ATTESTATION_OLD_HEAD with relaunch guidance", status, body)
	}
	assertOrderedPlace(r, task, 2)

	critic.endTurn()
	prompt, ok := critic.receiveWithin(stepRecordsWait, func(c *stepClaimant) {
		next := lastLaunch(t, r.rt, c.token)
		if next.Generation <= spec.Generation || next.ReviewHead != moved || next.ReviewBase != base || resumedSession(next) != c.session {
			t.Fatalf("critic relaunched at %s..%s in generation %d resuming %q, want %s..%s after generation %d resuming %q",
				next.ReviewBase, next.ReviewHead, next.Generation, resumedSession(next), base, moved, spec.Generation, c.session)
		}
		c.attach(next)
	})
	if !ok || critic.bootToken == spec.BootToken || !strings.Contains(prompt.Message, moved) {
		t.Fatalf("critic was not prompted at the relaunched head %s: %+v", moved, prompt)
	}
	if _, begun := critic.begunAt(prompt); !begun {
		critic.answer()
		critic.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	}
	critic.waitState(supervise.StateWorking)
	pass.Commit = moved
	if status, body := r.complete(critic, pass); status != http.StatusOK {
		t.Fatalf("critic completion at the launch head and current branch head = %d %s, want 200", status, body)
	}
	critic.endTurn()
	r.waitPhase(phase.Accepting)
	if into := r.signOff(r.key); into != phase.Verifying && into != phase.Done {
		t.Fatalf("owner acceptance reached %s, want verifying or done without a merge", into)
	}
	if pulls := r.repo.PullRequests(); len(pulls) != 0 {
		t.Errorf("GitHub has pull requests %+v, want none", pulls)
	}
	if got := r.repo.Head(t, "main"); got != base {
		t.Errorf("main moved to %s, want %s", got, base)
	}
}

func TestAWorklessReviewerMustGiveAVerdictAndReturnOnlyToAnEarlierStep(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	r.givePlan("tester", "reviewer", "acceptance:owner")
	r.openGate(phase.Testing)
	r.assertNoWorkTaskHasNoBranch("a")
	r.work(claim.RoleTester, "test", api.HandoffCompleteRequest{Summary: "Tested the starting state", Verdict: "pass", Commit: stepRecordsHead}, phase.Reviewing)
	reviewer := r.worker(claim.RoleReviewer)
	reviewer.take()
	report := handoffReport(r.key, reviewer.session, "review")
	if status, body := r.complete(reviewer, api.HandoffCompleteRequest{
		Summary: "Reviewed the starting state", Report: report,
	}); status != http.StatusBadRequest || !strings.Contains(body, "REVIEWER_VERDICT_REQUIRED") {
		t.Fatalf("workless review without a verdict = %d %s, want 400 REVIEWER_VERDICT_REQUIRED", status, body)
	}
	var handoffs []ownerStepsHandoff
	if err := r.personRead("/api/v1/issues/"+r.key+"/handoffs", &handoffs); err != nil {
		t.Fatal(err)
	}
	if len(handoffs) != 1 || handoffs[0].Phase != "test" {
		t.Fatalf("the missing verdict left Dispatch handoffs %+v, want only the earlier test report", handoffs)
	}
	failed := api.HandoffCompleteRequest{
		Summary: "The starting state needs attention", Verdict: "fail", Report: report, ReturnTo: new(2),
	}
	if status, body := r.complete(reviewer, failed); status != http.StatusConflict || !strings.Contains(body, "RETURN_REFUSED") {
		t.Fatalf("workless review returning to its own step = %d %s, want 409 RETURN_REFUSED", status, body)
	}
	if status, body := r.complete(reviewer, failed); status != http.StatusConflict || !strings.Contains(body, "HANDOFF_ALREADY_RECORDED") {
		t.Errorf("replaying the refused return = %d %s, want 409 HANDOFF_ALREADY_RECORDED", status, body)
	}
	handoffs = nil
	if err := r.personRead("/api/v1/issues/"+r.key+"/handoffs", &handoffs); err != nil {
		t.Fatal(err)
	}
	if len(handoffs) != 2 {
		t.Fatalf("the invalid return and its retry left %d Dispatch handoffs, want the test report and one review report", len(handoffs))
	}
	if _, err := r.handoffRecorded(r.key, "review", reviewer.session, report); err != nil {
		t.Fatal(err)
	}
	if got := r.d.state().Issues[r.key].Phase; got != phase.Reviewing {
		t.Fatalf("the refused reviews moved into %s, want reviewing", got)
	}
	if status, body := r.complete(reviewer, api.HandoffCompleteRequest{
		Summary: "Reviewed the starting state", Verdict: "pass", Report: report,
	}); status != http.StatusOK {
		t.Fatalf("workless review with a pass and no return step = %d %s, want 200", status, body)
	}
	reviewer.endTurn()
	r.waitPhase(phase.Accepting)
}
