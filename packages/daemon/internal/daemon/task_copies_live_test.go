//go:build e2e

package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

const taskCopiesControlEnv = "TASK_COPIES_CONTROL"

var taskCopiesControls = map[string]string{
	"rows-deleted":              "two-tasks-two-copies",
	"working-copy-drops-branch": "two-tasks-two-copies",
	"no-needs":                  "d-starts-from-the-join",
	"starts-unrecorded":         "d-starts-from-the-join",
	"no-repair":                 "join-conflict-repaired",
	"lasts-unrecorded":          "join-conflict-repaired",
	"implementer-gone":          "one-pod",
	"calls-unread":              "one-pod",
}

type taskCopiesLive struct {
	*liveTasksRun
}

func newTaskCopiesLive(t *testing.T) *taskCopiesLive {
	t.Helper()
	fixtureenv.Live(t)
	proof := newLiveProof(t, "scripts/e2e/task-copies.sh")
	control := liveControlOf(t, taskCopiesControlEnv, taskCopiesControls)
	root := os.Getenv(testbuild.RootEnv)
	if root == "" {
		root = filepath.Join("..", "..", "..", "..")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	boot := (*tasksRig).boot
	if control == "working-copy-drops-branch" {
		boot = (*tasksRig).bootDroppingBranch
	}
	run := newLiveTasksRun(t, proof, startHandoffDispatch(t, root).scratchDispatch, 2, boot)
	run.variable, run.controls, run.control = taskCopiesControlEnv, taskCopiesControls, control
	return &taskCopiesLive{liveTasksRun: run}
}

func (l *taskCopiesLive) inCopy(task string, told toldCopy) {
	l.t.Helper()
	if told.branch == claim.IssueBranch(l.key) {
		on, err := l.git.Try(l.local(l.key, told.dir), "git", "rev-parse", "--abbrev-ref", "HEAD")
		if err != nil || strings.TrimSpace(on) != told.branch {
			l.t.Fatalf("task %s is told the working copy %s of %s, which holds no working copy of that branch in the issue's pod (git answered %q, %v)",
				task, told.dir, told.branch, strings.TrimSpace(on), err)
		}
		return
	}
	made, ok := l.copyOf(told.branch)
	if !ok {
		l.t.Fatalf("task %s is told the working copy %s of %s, and no run of `legion working-copy` made a working copy of %s", task, told.dir, told.branch, told.branch)
	}
	if made.dir != told.dir {
		l.t.Fatalf("task %s is told the working copy %s of %s, and `legion working-copy --branch %s` made %s", task, told.dir, told.branch, told.branch, made.dir)
	}
}

func (l *taskCopiesLive) onePod() {
	l.t.Helper()
	launches, creates := l.podLaunches()
	calls := l.rt.Calls()
	if l.control == "calls-unread" {
		launches, creates, calls = nil, nil, nil
		l.note("control calls-unread: the check reads no call of the runtime")
	}
	for _, issue := range l.issues {
		l.onePodOf(issue.key, launches, creates, calls)
	}
}

func (l *taskCopiesLive) implementerGone(c *stepClaimant) (*stepClaimant, taskStep) {
	l.t.Helper()
	if held := l.d.claim(c.token); held.Locator == nil {
		l.t.Fatalf("control implementer-gone: %s records no process to end", c.token)
	}
	l.ended[c.token] = true
	l.rt.ScriptProbeOf(c.token, fake.ProbeResult{Kind: runtime.Gone, Detail: "the driver ended the process"})
	c.closeConn()
	again, step := l.firstStepOf("d")
	if again.token != c.token || again.session != c.session {
		l.t.Fatalf("control implementer-gone: d's first step was sent again to %s in session %s, want %s in its session %s", again.token, again.session, c.token, c.session)
	}
	launches := 0
	for _, call := range l.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == c.token {
			launches++
		}
	}
	l.note("control implementer-gone: %s's process ended in its turn on d's first step and the runtime answered the daemon's probe that it was gone; the daemon launched %s %d times and sent it d's first step again in its session %s",
		c.token, c.token, launches, c.session)
	return again, step
}

func (r *tasksRig) bootDroppingBranch() {
	r.t.Helper()
	r.pod = &tasksPod{Runtime: fake.NewRuntime(), rig: r, pods: map[string]string{}, copies: map[string]podCopy{}, dropsBranch: true}
	r.boot()
}
