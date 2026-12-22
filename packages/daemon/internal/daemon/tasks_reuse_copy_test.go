// The whole-daemon test that the later steps of a task on its own branch work in the working copy
// its implementer made, on the tasks rig (tasksRig, tasks_rig_test.go).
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

// implementerTesterReviewer is a plan whose task b, on a branch of its own, runs an implementer, a
// tester and a reviewer; a runs an implementer on its own branch, and c needs both and runs a tester.
var implementerTesterReviewer = tasksPlan{order: []string{"a", "b", "c"},
	needs:   map[string][]string{"a": nil, "b": nil, "c": {"a", "b"}},
	attests: map[string][]string{"c": {"a", "b"}},
	steps:   map[string]string{"a": "implementer", "b": "implementer tester reviewer", "c": "tester"}}

// The tester and the reviewer of a task on its own branch work in the working copy its implementer
// made. The implementer's turn runs the `legion working-copy --branch <task branch>` its task
// offers, which makes the task's copy beside the issue's (`<key>.<part>`), commits there and pushes.
// The tester's and the reviewer's tasks then name that same directory on their working copy line,
// and the command each runs in its own turn answers that directory and makes no other copy: the
// pod's clone holds one worktree on b's branch, at the implementer's pushed commit. No send asked
// the runtime to adopt a working copy.
//
// The fault it catches: a release whose send changes a working copy for each step, or whose later
// roles each get a copy of their own, so the tester or the reviewer works somewhere the
// implementer's work is not. It fails on the release before this one, which adopted the working
// copy ahead of each phase task's prompt, a call to the runtime that the rig's startChange and this
// test's last check each fail on, and whose tasks offered no `legion working-copy`, so the rig's
// roles make no copy and the implementer of b is told a directory nobody made.
func TestATasksTesterAndReviewerWorkInTheCopyItsImplementerMade(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(implementerTesterReviewer)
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
			t.Fatalf("a run of `legion working-copy --branch %s` answered %q, want the copy its implementer made, %s", branch, run, dir)
		}
	}
	other, otherMade := r.pod.copies[claim.TaskBranch(r.key, "a")]
	copies := len(r.pod.copies)
	r.pod.mu.Unlock()
	if runs < 3 {
		t.Fatalf("the roles of b ran `legion working-copy --branch %s` %d times, want one run in the turn of each of its implementer, tester and reviewer", branch, runs)
	}
	if copies != 2 || !otherMade || other.dir == dir {
		t.Fatalf("the rig made %d task copies, with a's at %q; want one for a and one for b at %s", copies, other.dir, dir)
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
