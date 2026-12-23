package daemon

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// last task, needs both and checks their work without a pull request.
var implementerTesterReviewer = tasksPlan{order: []string{"a", "b", "c"},
	needs: map[string][]string{"a": nil, "b": nil, "c": {"a", "b"}},
	steps: map[string]string{"a": "implementer reviewer", "b": "implementer tester reviewer", "c": "implementer input-check"}}

func TestATasksTesterAndReviewerWorkInTheCopyItsImplementerMade(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlanWithInputCheck(implementerTesterReviewer)
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	for _, task := range []string{"a", "b"} {
		step, _ := taskStepOf(starts[task].prompt)
		r.workStep(starts[task].agent, step)
	}
	r.walkOn(func() bool { return r.took("b", phase.Reviewing) >= 1 })

	branch := claim.TaskBranch(r.key, "b")
	if told := r.told["b"]; told.branch != branch {
		t.Fatalf("task b's first step was told the working copy %+v, want its own branch %s", told, branch)
	}
	dir := r.taskDir(branch)
	seen := map[string]bool{}
	for _, step := range r.walked {
		if step.task != "b" {
			continue
		}
		seen[step.phase] = true
		if step.branch != branch || step.dir != dir {
			t.Fatalf("the %s step of b (%s) was told the working copy %s in %s, want the one its implementer made, %s in %s",
				step.phase, step.token, step.branch, step.dir, branch, dir)
		}
	}
	for _, at := range []phase.Phase{phase.Implementing, phase.Testing, phase.Reviewing} {
		if !seen[string(at)] {
			t.Fatalf("the walk took no %s step of b: it took %v", at, seen)
		}
	}

	made, ok := r.copyOf(branch)
	if !ok || made.dir != dir {
		t.Fatalf("the rig's copies hold %+v, %t for %s, want the one copy in %s", made, ok, branch, dir)
	}
	r.pod.mu.Lock()
	runs := 0
	for _, run := range r.pod.runs {
		if !strings.Contains(run, fmt.Sprintf(" %q -> ", branch)) {
			continue
		}
		runs++
		if !strings.HasSuffix(run, " -> "+dir) {
			r.pod.mu.Unlock()
			t.Fatalf("a working-copy command for %s answered %q, want the copy its implementer made, %s", branch, run, dir)
		}
	}
	copies := len(r.pod.copies)
	r.pod.mu.Unlock()
	if runs < 3 {
		t.Fatalf("the roles of b ran the working-copy command for %s %d times, want one run in each implementer, tester and reviewer turn", branch, runs)
	}
	if copies != 1 {
		t.Fatalf("the rig made %d task copies, want the one of %s", copies, branch)
	}
	located, err := workspace.Location(sandbox.TreeRoot, r.issueRepo(), r.key)
	if err != nil {
		t.Fatal(err)
	}
	worktrees := 0
	for _, line := range strings.Split(r.inPod(located.Clone, "worktree", "list", "--porcelain"), "\n") {
		if line == "branch refs/heads/"+branch {
			worktrees++
		}
	}
	if worktrees != 1 {
		t.Fatalf("the issue's clone holds %d worktrees of %s, want the one its implementer's command made", worktrees, branch)
	}
	if head := r.inPod(dir, "rev-parse", "HEAD"); head != r.lasts["b"] {
		t.Fatalf("the copy %s stands at %s once b's reviewer has its task, want the commit its implementer pushed, %s", dir, head, r.lasts["b"])
	}
	if adopted := r.rt.CallsOf("AdoptWorkingCopy"); len(adopted) != 0 {
		t.Fatalf("the daemon asked the runtime to adopt a working copy %d times (%+v), want no send to change any copy", len(adopted), adopted)
	}
}
