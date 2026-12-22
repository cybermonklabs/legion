//go:build e2e

// Live checks for distinct working copies, input ancestry, conflict repair and one pod per issue.
// scripts/e2e/task-copies.sh builds this driver with the e2e tag.
//
// The run around the checks is tasks.sh's (liveTasksRun, tasks_live_test.go): the package's rig of
// a plan of several tasks (tasksRig, tasks_rig_test.go) booted under the Kubernetes runtime's fake
// over two issues of one project on the real Dispatch this checkout builds, with dispatch_url at
// it, so register_plan reads each plan.md from Dispatch with the daemon's own client. GitHub is
// the rig's fake API over a real git repository, so each task's branch, the join of its needs and
// each pull request are ones git can read. Each issue's agents start in its one pod, a directory
// of the driver's own. The fixture follows the agent's working-copy command and merges the
// input revisions in the task before the implementer commits and pushes. Pull request review
// arrives through the broker. The walk takes the steps in the order the daemon gives them.
//
// TASK_COPIES_CONTROL names one control, a change of the driver's input that one check must fail
// on (taskCopiesControls); a run with a control never passes.
package daemon

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

// taskCopiesControlEnv names the control a run of task-copies.sh makes; unset or empty, it makes
// none.
const taskCopiesControlEnv = "TASK_COPIES_CONTROL"

// taskCopiesControls is each control of task-copies.sh, by its value of taskCopiesControlEnv, and
// the check it must fail, as the script's header names them.
var taskCopiesControls = map[string]string{
	// the example issue's plan rows deleted once its plan is given: two-tasks-two-copies reads no
	// task and ends UNKNOWN, never ok.
	"rows-deleted": "two-tasks-two-copies",
	// every role runs `legion working-copy` naming no branch, so it answers the issue's own working
	// copy alone, as a pod did before each task had a working copy of its own: b's step is told a
	// directory that no run of the command made.
	"working-copy-drops-branch": "two-tasks-two-copies",
	// c needs nothing, and e needs b and d: d starts from the join of a's work and c's alone,
	// which lacks b's. c's needs taken out alone would leave b needed by no task, a second last
	// task, which Legion refuses for the reason of one last task.
	"no-needs": "d-starts-from-the-join",
	// Forget the head d started its own work from. A missing head is UNKNOWN.
	"starts-unrecorded": "d-starts-from-the-join",
	// d ignores the input revisions in its task, so the repair never joins c's work.
	"no-repair": "join-conflict-repaired",
	// the last commits of the conflict issue's a and c forgotten before the check reads them: the
	// check reads no need's commit and ends UNKNOWN, never ok.
	"lasts-unrecorded": "join-conflict-repaired",
	// the process of the conflict issue's implementer of d ends while it works d's first step, and
	// the daemon launches it again with the task it held: a second launch of an agent that took a
	// step of that issue.
	"implementer-gone": "one-pod",
	// the check reads no call of the runtime: it reads no launch and ends UNKNOWN, never ok.
	"calls-unread": "one-pod",
}

// taskCopiesLive is one run of task-copies.sh's proof: the run over its two issues.
type taskCopiesLive struct {
	*liveTasksRun
}

// TestTaskCopiesLive drives the proof's checks against one booted daemon and one Dispatch, over two
// issues of one project: the first walks the example plan until e's first step, a and b at one
// time and each task in its own working copy, and the second is given the example plan with a and
// c changing the one line of x.txt main holds, walked until d's first step has resolved the conflict.
//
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

// newTaskCopiesLive is the run around task-copies.sh's checks: the broker the script names (or a
// skip naming the script), the control it names, and the run over two issues on a Dispatch the
// script's checkout builds (testbuild.RootEnv; the checkout four directories up where it names
// none, as a plain `go test -tags e2e` runs in the package's directory), booted with each role's
// `legion working-copy` naming no branch for the control working-copy-drops-branch.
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

// twoTasksTwoCopies is the check two-tasks-two-copies, on the spec's example plan (examplePlan):
// once the gate opens, a's and b's first steps are taken by two agents, each in a turn at one
// time; a's task names the issue's own working copy, on legion/<KEY>, and b's the one of
// legion/<KEY>.b, which b's agent's `legion working-copy --branch legion/<KEY>.b` made (inCopy):
// two directories. Each
// implementer then commits in the directory its task names.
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
		if state := l.d.claim(agent.token).State; state != string(supervise.StateWorking) {
			l.t.Fatalf("%s, which took task %s's first step, is %s, want working: a's and b's agents each in a turn at one time", agent.token, task, state)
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

// inCopy fails the check unless the directory told names, the working copy of task's first step,
// is one in the issue's pod on told's branch: for the issue's own branch, the working copy the
// pod's start made, and for a task's branch the one a role's `legion working-copy` made of it.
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

// dStartsFromTheJoin compares the commit where d began its own work and e's checkout
// against the commits pushed by their inputs.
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

// joinConflictRepaired is the check join-conflict-repaired, on the second issue, given the example
// plan, whose a and c each change the one line of x.txt main holds (the rig's conflicting walk):
// the walk plays each step until d's first step and then follows the input revisions in d's task.
// The repaired merge holds both inputs and precedes d's own commit. The implementer-gone control
// ends the process before it merges and completes the same task after the daemon relaunches it.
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

// onePod is the check one-pod, on each issue of the run: every launch of an agent of the issue went
// into its one pod, and each agent that took a step of the issue was launched once, and once more
// for each time the daemon started it again as a reviewer at a new head in its session
// (reviewerRestart), so every step it took, in every task, ran in that one session (onePodOf).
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

// implementerGone is the control implementer-gone, on the conflict issue's d, whose first step c
// took and works in its turn: c's process ends before c completes the step or does any of its work,
// its pane's connection with it, and the runtime answers the daemon's probe that it is gone, as a
// pane's exit is (stepClaimant.exit). The claim still holds its task, so the daemon judges a death
// with work outstanding, takes the task back and launches the claim again on its session
// (supervise's died, relaunchAfterFailure), and sends the new process that task again once it is
// ready. The walk meets the new launch as the pane of the same agent in its session (ended,
// attachOn), and answers that agent and the step sent again, which the check's walk then works.
// one-pod then fails on the second launch of an agent that took a step of the issue.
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

// bootDroppingBranch is the rig's boot (tasksRig.boot) over a pod whose roles' `legion
// working-copy` names no branch (tasksPod.dropsBranch), as a pod did before each task had a working
// copy of its own: it makes no working copy beside the issue's, whatever branch the task offers
// (the control working-copy-drops-branch).
func (r *tasksRig) bootDroppingBranch() {
	r.t.Helper()
	r.pod = &tasksPod{Runtime: fake.NewRuntime(), rig: r, pods: map[string]string{}, copies: map[string]podCopy{}, dropsBranch: true}
	r.boot()
}
