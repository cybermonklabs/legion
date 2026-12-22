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
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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
		if status, body := r.complete(start.agent, api.HandoffCompleteRequest{
			Summary: "Implemented " + task, Commit: head, Report: r.report(start.agent.session, "implement"),
		}); status != http.StatusOK {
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
		if status, body := r.complete(reviewer, api.HandoffCompleteRequest{
			Summary: "Reviewed the branch", Commit: head, Verdict: "pass", Report: r.report(reviewer.session, "review"),
		}); status != http.StatusOK {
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
