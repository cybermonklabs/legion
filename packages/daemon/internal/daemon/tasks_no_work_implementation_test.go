package daemon

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A role defined by the plan can do all the implementation. The owner can register
// the plan, and the coder's work gets reviewed, signed off, and merged. The coder also does the retro.
func TestACustomImplementationRoleCanMergeWithoutAnImplementerStep(t *testing.T) {
	t.Parallel()
	const task = "a"
	r := newTasksRig(t, false, stepOrderModel)
	registerOrderedPlan(r, stepOrderCoder+planOf("coder", "reviewer", "acceptance:owner"))
	r.openGate(phase.Step)

	coder, step := expectOrderedStep(r, task, 1, phase.Step)
	branch := claim.TaskBranch(r.key, task)
	if coder.role != "coder" || step.branch != branch || step.dir == "" {
		t.Fatalf("first step is given to %s on %q in %q, want coder on %q in its working copy", coder.role, step.branch, step.dir, branch)
	}
	if on := r.inPod(step.dir, "rev-parse", "--abbrev-ref", "HEAD"); on != branch {
		t.Fatalf("the coder's working copy is on %q, want %q", on, branch)
	}
	const work = "the work the coder wrote\n"
	if err := os.WriteFile(filepath.Join(r.local(r.key, step.dir), "a.txt"), []byte(work), 0o644); err != nil {
		t.Fatal(err)
	}
	r.inPod(step.dir, "add", "a.txt")
	r.inPod(step.dir, "commit", "--quiet", "-m", "Implement task a as coder")
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+branch)
	head := r.inPod(step.dir, "rev-parse", "HEAD")
	r.hub(task, http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{
		"title": r.key + ": " + task, "head": branch, "base": "main", "body": "Dispatch: " + r.key,
	}, http.StatusCreated, nil)
	number := r.openPullOf(branch)
	if number == 0 {
		t.Fatalf("no pull request was opened on the coder's branch %q", branch)
	}

	const summary = "Implemented task a"
	if status, body := r.complete(coder, api.HandoffCompleteRequest{Summary: summary, Commit: head});
		status != http.StatusBadRequest || !strings.Contains(body, "STEP_VERDICT_REQUIRED") {
		t.Fatalf("coder completion without a verdict = %d %s, want 400 STEP_VERDICT_REQUIRED", status, body)
	}
	if status, body := r.complete(coder, api.HandoffCompleteRequest{Summary: summary, Verdict: "pass"});
		status != http.StatusBadRequest || !strings.Contains(body, "commit is required") {
		t.Fatalf("coder completion without a commit = %d %s, want 400 requiring a commit", status, body)
	}
	if status, body := r.complete(coder, api.HandoffCompleteRequest{Summary: summary, Verdict: "pass", Commit: head}); status != http.StatusOK {
		t.Fatalf("coder completion with a verdict and commit = %d %s, want 200", status, body)
	}
	coder.endTurn()

	reviewer, review := expectOrderedStep(r, task, 2, phase.Reviewing)
	if reviewer.role != claim.RoleReviewer || review.branch != branch {
		t.Fatalf("the review went to %s on %q, want the reviewer on %q", reviewer.role, review.branch, branch)
	}
	r.review(reviewer, review)
	r.waitPhase(phase.Accepting)
	if into := r.signOff(r.key); into != phase.Merging {
		t.Fatalf("owner acceptance moved %s to %s, want merging", r.key, into)
	}

	// The merger and the coder's retro can arrive in either order.
	retro, step := r.stepWhere("task a's retro", func(step taskStep) bool {
		return step.task == task && step.phase == string(phase.Retro)
	})
	if retro.token != coder.token || retro.session != coder.session || step.branch != branch {
		t.Fatalf("retro went to %s in %s on %q, want %s in %s on %q", retro.token, retro.session, step.branch, coder.token, coder.session, branch)
	}
	r.retroOf(retro, step)
	merger, step := r.nextStep("task a's merge")
	if merger.role != claim.RoleMerger || step.task != task || step.phase != string(phase.Merging) || step.branch != branch {
		t.Fatalf("next prompt is %s's %s of %s on %q, want the merger of a on %q", merger.role, step.phase, step.task, step.branch, branch)
	}
	if status, body := r.complete(merger, api.HandoffCompleteRequest{Summary: "Merging task a", Commit: head}); status != http.StatusOK {
		t.Fatalf("merger completion before the merge = %d %s, want 200", status, body)
	}
	r.mergeOf(step)
	merger.endTurn()

	issue := recordOf(t, r.st.Pool(), r.records, r.key)
	main := r.repo.Head(t, "main")
	if got := issue.Merge; got.Number != number || got.Head != head || got.SHA != main || got.Base != "main" {
		t.Fatalf("recorded merge = %+v, want pull request #%d with head %s merged into main at %s", got, number, head, main)
	}
	if !r.ancestor(head, main) || r.fileAt(main, "a.txt") != work {
		t.Fatalf("main at %s does not contain the coder's commit %s and its work", main, head)
	}
	if launches := r.launchesOfRole(claim.RoleImplementer); len(launches) != 0 {
		t.Fatalf("a built-in implementer was launched: %v", launches)
	}

	r.waitSteps("the five passed records of the coder's task", func(read stepRecordsRead) error {
		if got := len(read.records()); got != 5 {
			return fmt.Errorf("the task has %d step records, want 5", got)
		}
		for _, want := range []struct {
			kind  string
			place int
			role  string
		}{
			{"step", 1, "coder"}, {"step", 2, "reviewer"}, {"step", 3, "acceptance"},
			{"retro", 0, "coder"}, {"merge", 0, "merger"},
		} {
			got := read.find(want.kind, want.place, 1)
			if got.Task != task || got.Role != want.role || got.EndedAt == nil || got.Result != "passed" {
				return fmt.Errorf("%s %d record = %+v, want task a passed by %s", want.kind, want.place, got, want.role)
			}
		}
		if got := read.find("step", 1, 1); got.Type != "implementation" || got.Session != coder.session || got.EndCommit == nil || *got.EndCommit != head {
			return fmt.Errorf("coder record = %+v, want implementation in %s completed at %s", got, coder.session, head)
		}
		if got := read.find("step", 2, 1); got.PullRequest == nil || *got.PullRequest != number || got.EndCommit == nil || *got.EndCommit != head {
			return fmt.Errorf("review record = %+v, want pull request #%d reviewed at %s", got, number, head)
		}
		if got := read.find("retro", 0, 1); got.Session != coder.session || got.Rating == nil || *got.Rating != 4 {
			return fmt.Errorf("retro record = %+v, want the coder's session %s and a rating of 4", got, coder.session)
		}
		return nil
	})
}
