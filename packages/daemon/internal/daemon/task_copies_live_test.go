//go:build e2e

// The live proof's driver of the working copies of the tasks of one issue: the owner of an issue
// gives Legion a plan of several tasks, and the whole daemon gives each task a working copy of its
// own. Two tasks run at one time, each agent in its turn in a directory of its own; a task that
// needs others starts from the join of their work; the first step of a task whose needs conflict
// is told to repair that join on its join branch; and every launch and every adoption of a working
// copy of an issue is in that issue's one pod. scripts/e2e/task-copies.sh builds this driver with
// `-tags e2e` and owns the nats-server and the PostgreSQL it runs against.
//
// The run around the checks is tasks.sh's (liveTasksRun, tasks_live_test.go): the package's rig of
// a plan of several tasks (tasksRig, tasks_rig_test.go) booted under the Kubernetes runtime's fake
// over two issues of one project on the real Dispatch this checkout builds, with dispatch_url at
// it, so register_plan reads each plan.md from Dispatch with the daemon's own client. GitHub is
// the rig's fake API over a real git repository, so each task's branch, the join of its needs and
// each pull request are ones git can read. Each issue's agents start in its one pod, a directory
// of the driver's own, where each adoption of a task's branch makes that task's working copy
// beside the issue's, from the branch as GitHub holds it, as the shim of an issue's pod makes it,
// and each agent works where its task says: an implementer commits in the directory its task names
// and pushes its task's branch, and the agent of a first step that is told to repair a join does
// so in its working copy (tasksRig.repairJoin). A review is a person's on the run's broker. The
// walk plays each step the daemon gives an agent of the issue it walks, in the order given
// (walkUntil), and never asks the daemon for a step in an order of its own.
//
// TASK_COPIES_CONTROL names one control, a change of the driver's input that one check must fail
// on (taskCopiesControls); a run with a control never passes.
package daemon

import (
	"context"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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
	// every adoption reaches the pod's shim naming no branch, so it makes the issue's own working
	// copy alone, as a shim did before each task had a working copy of its own: b's step is told a
	// directory that no adoption made.
	"adoption-drops-branch": "two-tasks-two-copies",
	// c needs nothing, and e needs b and d: d starts from the join of a's work and c's alone,
	// which lacks b's. c's needs taken out alone would leave b needed by no task, a second last
	// task, which Legion refuses for the reason of one last task.
	"no-needs": "d-starts-from-the-join",
	// the commit d's working copy started at forgotten before the check reads it: the check reads
	// no start and ends UNKNOWN, never ok.
	"starts-unrecorded": "d-starts-from-the-join",
	// the agent of d's first step acts on its task with the repair taken out of it, and does its
	// own work alone: the join branch never takes c's work.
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
// c changing the one line of x.txt main holds, walked until the first step of d has repaired the
// join GitHub refused.
func TestTaskCopiesLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does
	// (fixtureenv.Live, in newTaskCopiesLive).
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
// none, as a plain `go test -tags e2e` runs in the package's directory), booted over branchlessPod
// for the control adoption-drops-branch.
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
	if control == "adoption-drops-branch" {
		boot = (*tasksRig).bootBranchless
	}
	run := newLiveTasksRun(t, proof, startHandoffDispatch(t, root).scratchDispatch, 2, boot)
	run.variable, run.controls, run.control = taskCopiesControlEnv, taskCopiesControls, control
	return &taskCopiesLive{liveTasksRun: run}
}

// twoTasksTwoCopies is the check two-tasks-two-copies, on the spec's example plan (examplePlan):
// once the gate opens, a's and b's first steps are taken by two agents, each in a turn at one
// time; a's task names the issue's own working copy, on legion/<KEY>, and b's the one of
// legion/<KEY>.b, which the adoption of that branch made (inCopy): two directories. Each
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
	if l.control == "adoption-drops-branch" {
		l.note("control adoption-drops-branch: every adoption reaches the pod's shim naming no branch")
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
	l.note("a's agent %s is in its turn in %s, the issue's own working copy on %s, while b's agent %s is in its turn in %s, the working copy the adoption of %s made: two turns at one time in two directories",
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
// pod's start made, and for a task's branch the one the adoption of that branch made.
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
		l.t.Fatalf("task %s is told the working copy %s of %s, and no adoption made a working copy of %s", task, told.dir, told.branch, told.branch)
	}
	if made.dir != told.dir {
		l.t.Fatalf("task %s is told the working copy %s of %s, and the adoption of %s made %s", task, told.dir, told.branch, told.branch, made.dir)
	}
}

// dStartsFromTheJoin is the check d-starts-from-the-join, on the example plan given in
// two-tasks-two-copies: the walk plays every step the daemon gives until e's first step, which it
// takes. The last commits of a, of b and of c are each an ancestor of the commit d's working copy
// started at, the join of a's work and c's, which started from b's; the last commit of each other
// task is an ancestor of the commit e's started at; and c's and d's implementers each committed in
// the directory its task names.
func (l *taskCopiesLive) dStartsFromTheJoin() {
	l.t.Helper()
	l.walkUntil("the first step of task e", func(step taskStep) bool { return step.task == "e" && step.place == 1 })
	l.tasksNow("once e's first step was taken")
	for _, task := range []string{"c", "d"} {
		l.committedInItsCopy(task)
	}
	starts := map[string]string{}
	for _, task := range []string{"d", "e"} {
		if made, ok := l.copyOf(claim.TaskBranch(l.key, task)); ok {
			starts[task] = made.start
		}
	}
	if l.control == "starts-unrecorded" {
		delete(starts, "d")
		l.note("control starts-unrecorded: forgot the commit d's working copy started at")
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
				l.nothingRead("task %s's working copy started at %q and task %s's last commit is %q: the walk recorded no such commit", from.task, start, need, last)
			}
			if !l.ancestor(last, start) {
				l.t.Fatalf("task %s's working copy started at %s, which does not hold %s's last commit %s", from.task, start, need, last)
			}
			held = append(held, need+"'s "+last)
		}
		l.note("%s's working copy started at %s, which holds %s", from.task, start, strings.Join(held, ", "))
	}
}

// joinConflictRepaired is the check join-conflict-repaired, on the second issue, given the example
// plan, whose a and c each change the one line of x.txt main holds (the rig's conflicting walk):
// the walk plays every step the daemon gives until d's first step, which it takes. GitHub refused
// to join c into d's join branch, as the store held when that step was given, and its task tells
// its agent so and how to repair the join. The agent repairs it as its task says in d's working
// copy and pushes its own work (tasksRig.implement, repairJoin). The join branch then holds a's
// and c's last commits, and x.txt with both lines and no conflict marker, and d's own work starts
// from it. Under the control implementer-gone, the agent's process ends before it does any of
// that, and the agent works the step once the daemon has launched it again (implementerGone).
func (l *taskCopiesLive) joinConflictRepaired() {
	l.t.Helper()
	l.giveTasksPlan(examplePlan)
	l.tasksNow("once its plan was given")
	l.openGate(phase.Implementing)
	c, d := l.walkUntil("the first step of task d", func(step taskStep) bool { return step.task == "d" && step.place == 1 })
	l.tasksNow("once d's first step was taken")
	join := claim.TaskBranch(l.key, "d") + claim.JoinBranchSuffix
	if !slices.Equal(l.conflictsAtStart["d"], []string{"c"}) {
		l.t.Fatalf("when d's first step was given, the store held %v as the needs GitHub refused to join, want c", l.conflictsAtStart["d"])
	}
	if told := "GitHub could not join the work of task c into the join branch " + join; !strings.Contains(d.text, told) {
		l.t.Fatalf("d's first step is told %q, want it told %q and how to repair the join", d.text, told)
	}
	l.note("d's first step, given to %s in %s, is told that GitHub could not join c into %s, and how to repair it", c.token, d.dir, join)
	if l.control == "implementer-gone" {
		c, d = l.implementerGone(c)
	}
	followed := d
	if l.control == "no-repair" {
		followed.text = joinRepairPattern.ReplaceAllString(d.text, "")
		l.note("control no-repair: d's agent acts on its task with the repair taken out of it")
	}
	l.implement(c, followed)
	lasts := maps.Clone(l.lasts)
	if l.control == "lasts-unrecorded" {
		delete(lasts, "a")
		delete(lasts, "c")
		l.note("control lasts-unrecorded: forgot the last commits of %s's a and c", l.key)
	}
	joined := l.joinRepaired
	if joined == "" {
		l.t.Fatalf("GitHub holds no join branch %s of d once d's implementer pushed its work", join)
	}
	for _, need := range []string{"a", "c"} {
		last := lasts[need]
		if last == "" {
			l.nothingRead("the walk recorded no last commit of %s's task %s", l.key, need)
		}
		if !l.ancestor(last, joined) {
			l.t.Fatalf("d's join branch %s stands at %s once d's implementer pushed its work, which lacks %s's last commit %s", join, joined, need, last)
		}
	}
	x := l.fileAt(joined, "x.txt")
	for _, line := range []string{"the line task a wrote\n", "the line task c wrote\n"} {
		if !strings.Contains(x, line) {
			l.t.Fatalf("x.txt on d's join branch %s at %s holds %q, want the line of a and the line of c", join, joined, x)
		}
	}
	for _, marker := range []string{"<<<<<<<", "=======", ">>>>>>>"} {
		if strings.Contains(x, marker) {
			l.t.Fatalf("x.txt on d's join branch %s at %s holds the conflict marker %q: %q", join, joined, marker, x)
		}
	}
	if !l.ancestor(joined, lasts["d"]) {
		l.t.Fatalf("d's own work, %s, does not start from its repaired join %s", lasts["d"], joined)
	}
	l.note("%s stands at %s, which holds a's and c's last commits and x.txt %q with no conflict marker; d's own work %s starts from it", join, joined, x, lasts["d"])
}

// onePod is the check one-pod, on each issue of the run: every launch of an agent of the issue went
// into its one pod, every adoption of a working copy by a claim of the issue went to a process in
// that pod, and each agent that took a step of the issue was launched once, and once more for each
// time the daemon started it again as a reviewer at a new head in its session (reviewerRestart),
// so every step it took, in every task, ran in that one session (onePodOf).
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

// branchlessPod is the rig's pod whose shim takes every adoption as one naming no branch, as a shim
// did before each task had a working copy of its own: it makes no working copy beside the issue's,
// whatever branch the daemon names (the control adoption-drops-branch).
type branchlessPod struct{ *tasksPod }

// AdoptWorkingCopy is the pod's adoption (tasksPod.AdoptWorkingCopy) of no branch: the adoption
// as the daemon names it, with its branch dropped.
func (p branchlessPod) AdoptWorkingCopy(ctx context.Context, loc runtime.Locator, id runtime.GitIdentity, adoption runtime.Adoption) (runtime.Adopted, error) {
	adoption.Branch = ""
	return p.tasksPod.AdoptWorkingCopy(ctx, loc, id, adoption)
}

// bootBranchless is the rig's boot (tasksRig.boot) with the daemon's runtime the rig's pod as
// branchlessPod takes each adoption.
func (r *tasksRig) bootBranchless() {
	r.t.Helper()
	if r.logs == nil {
		r.logs, r.readClock = &syncBuffer{}, newSwitchClock(supervise.RealClock{})
	}
	r.pod = &tasksPod{Runtime: fake.NewRuntime(), rig: r, pods: map[string]string{}, copies: map[string]podCopy{}}
	r.pod.InPod = true
	r.rt, r.built = r.pod.Runtime, &built{}
	o := fakeRuntime(branchlessPod{r.pod}, r.built)
	o.clock = nil
	o.outboxSweep = time.Second
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.githubURL
	o.taskConfirmedApplied = r.confirmations.add
	o.totalsClock = r.readClock
	logger := slog.New(slog.NewMultiHandler(r.log().Handler(), slog.NewJSONHandler(r.logs, nil)))
	r.d = startDaemonLogging(r.t, r.cfg, o, logger)
}
