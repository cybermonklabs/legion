// Whole-daemon tests of an example plan and its legacy tester-only variant: tasks a and b
// `implementer:cd reviewer:r`, and e, which needs d, runs `implementer tester`.
// E's implementer prepares the branch and opens its pull request without changing the tree.
// Each test boots the daemon under the Kubernetes runtime's fake with a real git repository
// behind the fake GitHub, then walks the plan to its merge (tasksRig, tasks_rig_test.go).
package daemon

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func (r *tasksRig) startedAfter(task string, needs ...string) {
	r.t.Helper()
	states, seen := r.firstRunning[task]
	if !seen {
		r.t.Fatalf("the walk never saw task %s run", task)
	}
	for _, need := range needs {
		if !states[need].StepsPassed() {
			r.t.Fatalf("task %s started before %s passed its own steps: it stood %q. The tasks when %s first ran: %v",
				task, need, states[need], task, states)
		}
	}
}

func (r *tasksRig) startsFrom(task string, from ...string) {
	r.t.Helper()
	branch := claim.TaskBranch(r.key, task)
	made, ok := r.copyOf(branch)
	if !ok {
		r.t.Fatalf("no `legion working-copy` made the working copy of %s on %s", task, branch)
	}
	head := made.start
	if prepared := r.preparedHeads[task]; prepared != "" {
		head = prepared
	}
	for _, need := range from {
		last := r.lasts[need]
		if last == "" {
			r.t.Fatalf("the implementer of %s pushed no commit", need)
		}
		if !r.ancestor(last, head) {
			r.t.Fatalf("the work of %s, in %s, started at %s, which lacks the last commit %s of %s", task, made.dir, head, last, need)
		}
	}
}

func (r *tasksRig) committedInItsCopy(task string) {
	r.t.Helper()
	branch := claim.IssueBranch(r.key)
	if task != "a" {
		branch = claim.TaskBranch(r.key, task)
	}
	want := r.copyFor(branch)
	if told := r.told[task]; told != want {
		r.t.Fatalf("task %s was told the working copy %+v, want %+v", task, told, want)
	}
	if head := r.inPod(want.dir, "rev-parse", "HEAD"); head != r.lasts[task] {
		r.t.Fatalf("the implementer of %s pushed %s, and the directory its task names, %s, stands at %s", task, r.lasts[task], want.dir, head)
	}
}

func (r *tasksRig) readsTheJoinedTree(also map[string]string) {
	r.t.Helper()
	want := map[string]string{}
	for _, task := range []string{"a", "b", "c", "d"} {
		want[task+".txt"] = r.workOf(task)[task+".txt"]
	}
	for path, content := range also {
		want[path] = content
	}
	for path, content := range want {
		if r.tested[path] != content {
			r.t.Fatalf("the tester of e read %s as %q, want %q: it reads the joined tree. It read %v", path, r.tested[path], content, r.tested)
		}
	}
}

func (r *tasksRig) examplePreparation() {
	r.t.Helper()
	prep, test := r.stepOf("e", phase.Implementing, 1), r.stepOf("e", phase.Testing, 1)
	if prep.place != 1 || test.place != 2 || r.indexOf(prep) >= r.indexOf(test) || prep.token == test.token {
		r.t.Fatalf("e must run its implementer and then its original tester in separate claims: %v", r.walkedLines())
	}
	branch := claim.TaskBranch(r.key, "e")
	d, head := r.lasts["d"], r.lasts["e"]
	remote, tested := r.repo.Head(r.t, branch), r.inPod(test.dir, "rev-parse", "HEAD")
	if d == "" || prep.branch != branch || test.branch != branch || head != d || remote != d || tested != d {
		r.t.Fatalf("e must prepare and test %s at d's passed head %q: prep on %s pushed %q, origin holds %q, tester on %s read %q",
			branch, d, prep.branch, head, remote, test.branch, tested)
	}
	wantOpener := "agent-of-" + string(prep.token)
	var seen int
	for _, pull := range r.repo.PullRequests() {
		if pull.Head != branch {
			continue
		}
		seen++
		if pull.Base != "main" || pull.OpenedWith != wantOpener {
			r.t.Fatalf("the pull request #%d of e is against %s, opened with %q: want against main, opened by %s", pull.Number, pull.Base, pull.OpenedWith, wantOpener)
		}
	}
	if seen != 1 {
		r.t.Fatalf("GitHub holds %d pull requests on %s, want one opened by %s", seen, branch, wantOpener)
	}
}

func (r *tasksRig) inOnePod() {
	r.t.Helper()
	launches, creates := r.podLaunches()
	if len(creates) != 1 {
		r.t.Fatalf("the Kubernetes fake created the pods %v, want the one pod of %s", creates, r.key)
	}
	_, pod, _ := strings.Cut(creates[0], " ")
	for _, launch := range launches {
		if launch.pod != pod {
			r.t.Fatalf("%s of %s went into %s, not the one pod %s of the issue", launch.method, launch.claim, launch.pod, pod)
		}
	}
	for _, call := range r.rt.Calls() {
		if call.Method == "ReplacePod" || call.Method == "ReplaceIssuePod" || call.Method == "ReplaceRoundPodAtLaunch" {
			r.t.Fatalf("Legion asked the runtime for another pod: %s of %s", call.Method, call.PodUID)
		}
	}
}
