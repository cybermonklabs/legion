//go:build e2e

package daemon

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbuild"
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

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, in newTaskCopiesLive).
func TestTaskCopiesLive(t *testing.T) {
	l := newTaskCopiesLive(t)
	example, conflict := l.issues[0].key, l.issues[1].key
	l.note("Dispatch %s (database of its own), project %s whose default repository is %s, issues %s and %s; daemon at dispatch_url %s",
		l.dispatch.base, l.cfg.Project, liveRepo, example, conflict, l.cfg.DispatchURL)
	l.announce()
	l.check("two-tasks-two-copies", func() {
		l.startWalk(example, false)
		l.twoTasksTwoCopies()
	})
	l.check("d-starts-from-the-join", func() {
		l.on(example)
		l.dStartsFromTheJoin()
	})
	l.check("join-conflict-repaired", func() {
		l.startWalk(conflict, true)
		l.joinConflictRepaired()
	})
	l.check("one-pod", l.onePod)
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

func (l *taskCopiesLive) twoTasksTwoCopies() {
	l.t.Helper()
	ref := l.blockRef
	l.givePlanText(l.controlled("no-needs", l.planText(examplePlan),
		`{#c needs="`+ref("b")+`" `, `{#c `, `{#e needs="`+ref("d")+`" `, `{#e needs="`+ref("b")+` `+ref("d")+`" `))
	if l.control == "rows-deleted" {
		l.deletePlanRows()
		l.note("control rows-deleted: deleted %s's rows from plan_steps, plan_tasks and issue_plans", l.key)
	}
	if l.control == "working-copy-drops-branch" {
		l.note("control working-copy-drops-branch: every role runs `legion working-copy` naming no branch")
	}
	l.tasksNow("once its plan was given")
	l.openGate(phase.Implementing)
	starts := l.takeStartsOf("a", "b")
	l.tasksNow("once the first steps of a and b were both taken")
	for _, task := range []string{"a", "b"} {
		agent := starts[task].agent
		if held := l.d.claim(agent.token); !claimHeldIn(held, supervise.StateWorking, nil) {
			l.t.Fatalf("%s, which took task %s's first step, is %s (inTurn %t), want working: a's and b's agents each in a turn at one time", agent.token, task, held.State, held.InTurn)
		}
	}
	a, b := l.told["a"], l.told["b"]
	if want := l.copyFor(claim.IssueBranch(l.key)); a != want {
		l.t.Fatalf("task a's first step was told the working copy %+v, want the issue's own, %+v", a, want)
	}
	if branch := claim.TaskBranch(l.key, "b"); b != l.copyFor(branch) {
		l.t.Fatalf("task b's first step was told the working copy %+v, want its own, on %s in %s", b, branch, l.taskDir(branch))
	}
	l.inCopy("a", a)
	l.inCopy("b", b)
	if a.dir == b.dir {
		l.t.Fatalf("tasks a and b, in a turn at one time, both work in %s, want two working copies", a.dir)
	}
	l.note("a's agent %s is in its turn in %s, the issue's own working copy on %s, while b's agent %s is in its turn in %s, the working copy its `legion working-copy --branch %s` made: two turns at one time in two directories",
		starts["a"].agent.token, a.dir, a.branch, starts["b"].agent.token, b.dir, b.branch)
	for _, task := range []string{"a", "b"} {
		step, _ := taskStepOf(starts[task].prompt)
		l.workStep(starts[task].agent, step)
		l.committedInItsCopy(task)
	}
	l.note("a's and b's implementers each committed in the directory its task names and pushed %s and %s", l.lasts["a"], l.lasts["b"])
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

func (l *taskCopiesLive) dStartsFromTheJoin() {
	l.t.Helper()
	l.walkUntil("the first step of task e", func(step taskStep) bool { return step.task == "e" && step.place == 1 })
	l.tasksNow("once e's first step was taken")
	for _, task := range []string{"c", "d"} {
		l.committedInItsCopy(task)
	}
	starts := map[string]string{"d": l.preparedHeads["d"]}
	if made, ok := l.copyOf(claim.TaskBranch(l.key, "e")); ok {
		starts["e"] = made.start
	}
	if l.control == "starts-unrecorded" {
		delete(starts, "d")
		l.note("control starts-unrecorded: forgot the head d began its own work from")
	}
	for _, from := range []struct {
		task  string
		holds []string
	}{{"d", []string{"a", "b", "c"}}, {"e", []string{"a", "b", "c", "d"}}} {
		start := starts[from.task]
		var held []string
		for _, need := range from.holds {
			last := l.lasts[need]
			if start == "" || last == "" {
				l.nothingRead("task %s's start head is %q and task %s's last commit is %q: the walk recorded no such commit", from.task, start, need, last)
			}
			if !l.ancestor(last, start) {
				l.t.Fatalf("task %s began work at %s, which does not hold %s's last commit %s", from.task, start, need, last)
			}
			held = append(held, need+"'s "+last)
		}
		l.note("%s began work at %s, which holds %s", from.task, start, strings.Join(held, ", "))
	}
}

func (l *taskCopiesLive) joinConflictRepaired() {
	l.t.Helper()
	l.giveTasksPlan(examplePlan)
	l.tasksNow("once its plan was given")
	l.openGate(phase.Implementing)
	c, d := l.walkUntil("the first step of task d", func(step taskStep) bool { return step.task == "d" && step.place == 1 })
	l.tasksNow("once d's first step was taken")
	branch := claim.TaskBranch(l.key, "d")
	if l.control == "implementer-gone" {
		c, d = l.implementerGone(c)
	}
	followed := d
	if l.control == "no-repair" {
		followed.text = inputRevisionsLine.ReplaceAllString(d.text, "")
		l.note("control no-repair: d's agent ignores the input revisions")
	}
	l.implement(c, followed)
	if l.conflictedInput != "c" {
		l.t.Fatalf("d's agent hit a conflict merging %q, want c", l.conflictedInput)
	}
	lasts := maps.Clone(l.lasts)
	if l.control == "lasts-unrecorded" {
		delete(lasts, "a")
		delete(lasts, "c")
		l.note("control lasts-unrecorded: forgot the last commits of %s's a and c", l.key)
	}
	joined := l.joinRepaired
	if joined == "" {
		l.t.Fatalf("d's agent recorded no repaired merge on %s", branch)
	}
	for _, need := range []string{"a", "c"} {
		last := lasts[need]
		if last == "" {
			l.nothingRead("the walk recorded no last commit of %s's task %s", l.key, need)
		}
		if !l.ancestor(last, joined) {
			l.t.Fatalf("the repair on %s at %s lacks task %s's last commit %s", branch, joined, need, last)
		}
	}
	x := l.fileAt(joined, "x.txt")
	for _, line := range []string{"the line task a wrote\n", "the line task c wrote\n"} {
		if !strings.Contains(x, line) {
			l.t.Fatalf("x.txt in the repair on %s at %s holds %q, want the lines of a and c", branch, joined, x)
		}
	}
	for _, marker := range []string{"<<<<<<<", "=======", ">>>>>>>"} {
		if strings.Contains(x, marker) {
			l.t.Fatalf("x.txt in the repair on %s at %s holds the conflict marker %q: %q", branch, joined, marker, x)
		}
	}
	if !l.ancestor(joined, lasts["d"]) {
		l.t.Fatalf("d's own work, %s, does not start from its repaired join %s", lasts["d"], joined)
	}
	l.note("the repair on %s at %s holds a's and c's last commits and x.txt %q with no conflict marker; d's own work %s starts from it", branch, joined, x, lasts["d"])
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
