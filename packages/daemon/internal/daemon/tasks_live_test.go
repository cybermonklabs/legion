//go:build e2e

// The live proof's driver of a plan of several tasks: the owner of an issue gives Legion a plan
// whose tasks need each other, and the whole daemon runs each task once the tasks it needs have
// passed their own steps, two at one time where neither needs the other; holds a step whose agent
// works a step of another task until that agent is free; takes a later version of the plan by the
// state of each task; and refuses a plan whose needs form a cycle. A person reads each task, its
// needs and the state of each planned step with the real `dispatch steps`, while two tasks run and
// once the issue is done. The joined case (tasks_joined_live_test.go) runs two implementation
// tasks at one time and a third that tests and reviews their joined work, whose attestation of
// that work gates the merge, across restarts of the daemon, beside an issue of one task the
// release before left. scripts/e2e/tasks.sh builds this driver with `-tags e2e` and owns the
// nats-server and the PostgreSQL it runs against.
//
// The rig is the package's rig of a plan of several tasks (tasksRig, tasks_rig_test.go), booted
// under the Kubernetes runtime's fake over four issues of one project on the real Dispatch this
// checkout builds (startHandoffDispatch), with dispatch_url at it (newLiveTasksRun):
// register_plan reads each version of plan.md from Dispatch with the daemon's own client, and
// each step record and the plan node go through the daemon's outbox to the real routes. GitHub is
// the rig's fake API over a real repository, so each task's branch, join and pull request are
// ones git can read; a review is a person's on the run's broker, and the merge is GitHub's
// envelope there. The walk plays each agent of the issue it walks as the rig's walk plays it
// (walkUntil), and no agent of another issue of the run. The reader of the steps is the real CLI
// as a person of the project, with the personal token Dispatch minted for that person
// (stepRecordsLive). The joined case runs on a run of its own, a second daemon on the same broker
// and Dispatch, booted once the first has stopped (joinedCase).
//
// What is stood in for lies outside the plan: GitHub's REST API, the Apps' tokens, Envoy's
// listener, and the panes, which the rig's fake runtime launches into each issue's one pod and the
// driver plays. TASKS_CONTROL names one control, a change of the driver's input that one check
// must fail on, or a change of the daemon's own code that tasks.sh makes before it builds this
// driver (tasksControls); a run with a control never passes. task_copies_live_test.go's driver
// runs on the same run around its checks (liveTasksRun).
package daemon

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const tasksControlEnv = "TASKS_CONTROL"

const joinedControlPrefix = "joined-"

var tasksControls = map[string]string{
	"c-needs-nothing":             "tasks-at-one-time",
	"rows-deleted":                "tasks-at-one-time",
	"node-task-deleted":           "steps-read",
	"y-own-agent":                 "step-waits-for-agent",
	"v3-changes-g":                "later-version",
	"cycle-cut":                   "cycle-refused",
	"joined-shared-agent":         "joined-concurrent",
	"joined-needs-attested":       "joined-start-after-own-pass",
	"joined-first-need-only":      "joined-initial-ancestry",
	"joined-return-both":          "joined-only-a-returned",
	"joined-old-rejoin":           "joined-fix-ancestry",
	"joined-tester-new-session":   "joined-tester-session",
	"joined-review-early":         "joined-fix-ancestry",
	"joined-review-rejoin":        "joined-review-sequence",
	"joined-stale-evidence":       "joined-stale-rejected",
	"joined-own-pass-is-attested": "joined-merge-gated",
	"joined-old-pass-attests":     "joined-post-fix-unattested",
	"joined-merge-never":          "joined-merge-ready",
	"joined-merge-rejoin":         "joined-review-sequence",
	"joined-retro-start-lost":     "joined-retro-start",
	"joined-merger-start-lost":    "joined-merger-start",
	"joined-replay-state-lost":    "joined-restart-replay",
	"joined-one-task-replaced":    "joined-old-one-task",
}

type tasksLive struct {
	*liveTasksRun
	test         *testing.T
	proof        liveProof
	dispatch     *scratchDispatch
	root         string
	runsControl  string
	announced    bool
	reads        *stepRecordsLive
	overlap      string
	overlapWrong error
}

// TestTasksLive drives the proof's checks against one Dispatch, over two runs one after another:
// four issues of one project on one daemon (fourIssues), and the joined case on a daemon of its own
// (joinedCase). Of the four, the first walks the example plan to its merge and is read with
// `dispatch steps` while a and b both run and once it is done, the second runs two tasks whose
// steps are of the one key k, the third is given two later versions while its first task runs, and
// the fourth is given a plan whose needs form a cycle. A run whose control is the joined case's
// walks that case first: a control tasks.sh makes in the daemon's code reaches the four issues'
// plans too (step-waits-for-agent's z needs two tasks of one step each, as the joined case's c
// does), and the check the control names must be the one that fails.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, in newTasksLive).
func TestTasksLive(t *testing.T) {
	l := newTasksLive(t)
	if strings.HasPrefix(l.runsControl, joinedControlPrefix) {
		l.joinedCase()
		l.fourIssues()
		return
	}
	l.fourIssues()
	l.joinedCase()
}

func (l *tasksLive) fourIssues() {
	t := l.test
	t.Helper()
	run := newLiveTasksRun(t, l.proof, l.dispatch, 4, (*tasksRig).boot)
	run.variable, run.controls, run.control = tasksControlEnv, tasksControls, l.runsControl
	l.liveTasksRun = run
	l.reads = &stepRecordsLive{stepRecordsRig: run.stepRecordsRig, root: l.root, cliHome: t.TempDir()}
	l.reads.mintReader("tasks-reader")
	example, agents, change, cycle := l.issues[0].key, l.issues[1].key, l.issues[2].key, l.issues[3].key
	l.note("Dispatch %s (database of its own), project %s whose default repository is %s, issues %s, %s, %s and %s; daemon at dispatch_url %s",
		l.dispatch.base, l.cfg.Project, liveRepo, example, agents, change, cycle, l.cfg.DispatchURL)
	l.announceOnce(run)
	l.check("tasks-at-one-time", func() {
		l.startWalk(example, false)
		l.tasksAtOneTime()
	})
	l.check("steps-read", func() {
		l.on(example)
		l.stepsRead()
	})
	l.check("step-waits-for-agent", func() {
		l.startWalk(agents, false)
		l.stepWaitsForAgent()
	})
	l.check("later-version", func() {
		l.startWalk(change, false)
		l.laterVersion()
	})
	l.check("cycle-refused", func() {
		l.startWalk(cycle, false)
		l.cycleRefused()
	})
	l.d.stop()
}

func (l *tasksLive) announceOnce(run *liveTasksRun) {
	if !l.announced {
		run.announce()
		l.announced = true
	}
}

func newTasksLive(t *testing.T) *tasksLive {
	t.Helper()
	fixtureenv.Live(t)
	proof := newLiveProof(t, "scripts/e2e/tasks.sh")
	control := liveControlOf(t, tasksControlEnv, tasksControls)
	root := liveCLICheckout(t)
	return &tasksLive{test: t, proof: proof, dispatch: startHandoffDispatch(t, root).scratchDispatch, root: root, runsControl: control}
}

func (l *tasksLive) tasksAtOneTime() {
	l.t.Helper()
	ref := l.blockRef
	l.givePlanText(l.controlled("c-needs-nothing", l.planText(examplePlan),
		`{#c needs="`+ref("b")+`" `, `{#c `, `{#d needs="`+ref("a")+` `+ref("c")+`" `, `{#d needs="`+ref("a")+` `+ref("b")+` `+ref("c")+`" `))
	if l.control == "rows-deleted" {
		l.deletePlanRows()
		l.note("control rows-deleted: deleted %s's rows from plan_steps, plan_tasks and issue_plans", l.key)
	}
	l.tasksNow("once its plan was given")
	l.openGate(phase.Implementing)
	starts := l.takeStartsOf("a", "b")
	tasks := l.tasksNow("once the first steps of a and b were both taken")
	for _, task := range []string{"a", "b"} {
		if tasks[task].state != string(record.TaskRunning) {
			l.t.Fatalf("task %s of %s stands %s once its first step was taken, want running", task, l.key, tasks[task].state)
		}
	}
	for _, task := range []string{"c", "d", "e"} {
		if tasks[task].state != string(record.TaskWaiting) {
			l.t.Fatalf("task %s of %s stands %s while a and b run and neither has passed its own steps, want waiting: c starts once b has passed its own steps, d once a and c have, e once d has",
				task, l.key, tasks[task].state)
		}
	}
	a, b := l.told["a"], l.told["b"]
	if a.dir == "" || b.dir == "" || a.dir == b.dir {
		l.t.Fatalf("the first steps of a and b were told the working copies %+v and %+v, want two directories", a, b)
	}
	l.note("a and b run at one time, neither done, a's agent %s in %s and b's agent %s in %s; c, d and e wait",
		starts["a"].agent.token, a.dir, starts["b"].agent.token, b.dir)
	l.readOverlap()
	for _, task := range []string{"a", "b"} {
		step, _ := taskStepOf(starts[task].prompt)
		l.workStep(starts[task].agent, step)
	}
	l.walkUntil("the next step of "+l.key, nil)
	l.tasksNow("once e's pull request merged")
	l.startedAfter("c", "b")
	l.startedAfter("d", "a", "c")
	l.startedAfter("e", "d")
	l.note("c started once b had passed its own steps, d once a and c had, e once d had; e's pull request merged and %s is done", l.key)
	launches, creates := l.podLaunches()
	l.onePodOf(l.key, launches, creates, l.rt.Calls())
}

func (l *tasksLive) readOverlap() {
	l.t.Helper()
	l.overlap, l.overlapWrong = l.readStepsUntil(overlapRuns)
	if l.overlapWrong == nil {
		l.overlapWrong = planLinesHold(l.overlap, exampleTaskLines(func(task string, place int) string {
			if place == 1 && (task == "a" || task == "b") {
				return "running"
			}
			return "not started"
		}))
	}
	l.note("read `dispatch steps --issue %s` as the person while a and b both run; steps-read judges it", l.key)
}

func (l *tasksLive) stepsRead() {
	l.t.Helper()
	l.note("`dispatch steps --issue %s` as the person while a and b both ran:", l.key)
	for _, line := range strings.Split(strings.TrimSpace(l.overlap), "\n") {
		l.note("  %s", line)
	}
	if l.overlapWrong != nil {
		l.t.Fatalf("the read of `dispatch steps --issue %s` while a and b both ran does not hold: %v", l.key, l.overlapWrong)
	}
	if l.control == "node-task-deleted" {
		l.dropFromPlanNode("e")
	}
	out, wrong := l.readStepsUntil(doneRuns)
	l.note("`dispatch steps --issue %s` as the person once the issue was done:", l.key)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		l.note("  %s", line)
	}
	if wrong != nil {
		l.t.Fatalf("the read of `dispatch steps --issue %s` once the issue was done does not hold its runs: %v", l.key, wrong)
	}
	if wrong := planLinesHold(out, exampleTaskLines(func(string, int) string { return "passed" })); wrong != nil {
		l.t.Fatalf("the read of `dispatch steps --issue %s` once the issue was done: %v", l.key, wrong)
	}
}

func (l *tasksLive) readStepsUntil(holds func(key, out string) error) (string, error) {
	l.t.Helper()
	for deadline := time.Now().Add(stepRecordsWait); ; time.Sleep(time.Second) {
		out, code := l.reads.steps()
		wrong := holds(l.key, out)
		if code != 0 {
			wrong = fmt.Errorf("`dispatch steps --issue %s` exited %d", l.key, code)
		}
		if wrong == nil || time.Now().After(deadline) {
			return out, wrong
		}
	}
}

func exampleTaskLines(state func(task string, place int) string) []string {
	var lines []string
	for _, task := range examplePlan.order {
		var steps []string
		for i, step := range strings.Fields(examplePlan.steps[task]) {
			steps = append(steps, fmt.Sprintf("%d %s %s", i+1, step, state(task, i+1)))
		}
		lines = append(lines, fmt.Sprintf("task %s needs [%s]: %s", task, strings.Join(examplePlan.needs[task], ","), strings.Join(steps, ", ")))
	}
	return lines
}

func taskLinesOf(out string) []string {
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if fields := strings.Fields(line); len(fields) > 2 && fields[0] == "task" && fields[2] == "needs" {
			lines = append(lines, line)
		}
	}
	return lines
}

func planLinesHold(out string, want []string) error {
	got := taskLinesOf(out)
	for _, line := range want {
		if !slices.Contains(got, line) {
			return fmt.Errorf("it prints no line %q; its lines of the plan's tasks are %q", line, got)
		}
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("its lines of the plan's tasks are %q, want %q", got, want)
	}
	return nil
}

var stepRecordTypes = map[string]string{"implementer": "implementation", "reviewer": "review", "tester": "testing"}

func overlapRuns(key, out string) error {
	printed, err := parseSteps(key, out)
	if err != nil {
		return err
	}
	if printed.tasks != 5 || len(printed.lines) != 2 {
		return fmt.Errorf("the header says %d steps in %d tasks, want 2 steps in 5 tasks", printed.steps, printed.tasks)
	}
	agents := map[string]bool{}
	for _, task := range []string{"a", "b"} {
		i := slices.IndexFunc(printed.lines, func(line stepLine) bool { return line.task == task })
		if i < 0 {
			return fmt.Errorf("no run of task %s", task)
		}
		line := printed.lines[i]
		if line.kind != "step" || line.step != 1 || line.attempt != 1 || line.role != "implementer" || line.typ != stepRecordTypes["implementer"] ||
			line.ended != "running" || line.result != "running" || line.agent == "-" {
			return fmt.Errorf("task %s's run prints %q: want step 1 of the implementer, attempt 1, running, with an agent", task, line.text)
		}
		agents[line.agent] = true
	}
	if len(agents) != 2 {
		return fmt.Errorf("the runs of a and b print the agents %v, want two agents", slices.Sorted(maps.Keys(agents)))
	}
	return nil
}

func doneRuns(key, out string) error {
	printed, err := parseSteps(key, out)
	if err != nil {
		return err
	}
	if printed.tasks != 5 {
		return fmt.Errorf("the header says %d steps in %d tasks, want 5 tasks", printed.steps, printed.tasks)
	}
	if i := slices.IndexFunc(printed.lines, func(line stepLine) bool { return !printedMoment(line.ended) }); i >= 0 {
		return fmt.Errorf("the run %q has not ended", printed.lines[i].text)
	}
	find := func(task, kind string, place int) (stepLine, error) {
		i := slices.IndexFunc(printed.lines, func(line stepLine) bool {
			return line.task == task && line.kind == kind && line.step == place && line.attempt == 1
		})
		if i < 0 {
			return stepLine{}, fmt.Errorf("no run of task %s's %s %d", task, kind, place)
		}
		if line := printed.lines[i]; line.result != "passed" {
			return line, fmt.Errorf("task %s's %s %d prints %q: want it ended passed", task, kind, place, line.text)
		}
		return printed.lines[i], nil
	}
	for _, task := range examplePlan.order {
		for i, step := range strings.Fields(examplePlan.steps[task]) {
			role, _, _ := strings.Cut(step, ":")
			line, err := find(task, "step", i+1)
			if err != nil {
				return err
			}
			if line.role != role || line.typ != stepRecordTypes[role] || line.agent == "-" {
				return fmt.Errorf("task %s's step %d prints %q: want the role %s, the type %s and an agent", task, i+1, line.text, role, stepRecordTypes[role])
			}
		}
	}
	for _, kind := range []string{"retro", "merge"} {
		if _, err := find("e", kind, 0); err != nil {
			return err
		}
	}
	return nil
}

func (l *tasksLive) dropFromPlanNode(task string) {
	l.t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, l.dispatch.database)
	if err != nil {
		l.t.Fatalf("connect to Dispatch's store: %v", err)
	}
	defer conn.Close(ctx)
	tag, err := conn.Exec(ctx, `update workflow_nodes n set attributes = jsonb_set(n.attributes, '{tasks}',
			(select coalesce(jsonb_agg(held), '[]'::jsonb) from jsonb_array_elements(n.attributes->'tasks') held where held->>'id' <> $2))
		from workflow_tuples t
		where t.to_kind = 'issue' and t.to_id = $1 and t.kind = 'part_of' and t.from_kind = 'plan' and t.asserted
			and n.kind = t.from_kind and n.id = t.from_id and n.attributes->'tasks' @> jsonb_build_array(jsonb_build_object('id', $2::text))`,
		l.key, task)
	if err != nil {
		l.t.Fatalf("delete task %s from the plan node of %s: %v", task, l.key, err)
	}
	if tag.RowsAffected() != 1 {
		l.t.Fatalf("the delete of task %s changed %d plan nodes of %s, want 1", task, tag.RowsAffected(), l.key)
	}
	l.note("control node-task-deleted: deleted task %s from the plan node of %s in Dispatch's store", task, l.key)
}

var agentsPlan = tasksPlan{order: []string{"x", "y", "z"}, needs: map[string][]string{"z": {"x", "y"}},
	steps: map[string]string{"x": "implementer:k", "y": "implementer:k", "z": "tester"}}

func (l *tasksLive) stepWaitsForAgent() {
	l.t.Helper()
	l.givePlanText(l.controlled("y-own-agent", l.planText(agentsPlan),
		`{#y steps="implementer:k"}`, `{#y steps="implementer"}`))
	l.tasksNow("once its plan was given")
	l.openGate(phase.Implementing)
	l.waitTasks("x and y running once its gate opened", func(tasks map[string]liveTask) bool {
		return tasks["x"].state == string(record.TaskRunning) && tasks["y"].state == string(record.TaskRunning)
	})
	l.tasksNow("once its gate opened")
	tasks := l.waitTasks("y's step out of the wait for its join, the branch Legion makes for it,", func(tasks map[string]liveTask) bool {
		return tasks["y"].state != string(record.TaskRunning) || tasks["y"].wait != string(record.StepWaitJoin)
	})
	l.tasksNow("once y's step left the wait for its join")
	l.yWaits(tasks["y"], "once its step left the wait for its join")
	k, x := l.firstStepOf("x")
	l.note("k's claim %s, session %s, works x's step", k.token, k.session)
	l.yWaits(l.tasks()["y"], "while k works x's step")
	l.workStep(k, x)
	c, y := l.firstStepOf("y")
	if c.token != k.token {
		l.t.Fatalf("y's step was given to %s, want k's claim %s, the agent of x's step", c.token, k.token)
	}
	if got := l.d.claim(k.token).Session; got != k.session {
		l.t.Fatalf("k's claim holds the session %q at y's step, want %q, the session of x's step", got, k.session)
	}
	if launches := l.roleLaunches(claim.RoleImplementer); !slices.Equal(launches, []string{string(k.token)}) {
		l.t.Fatalf("the implementers of %s were launched %v, want k's claim %s once: y's step in the session of x's", l.key, launches, k.token)
	}
	l.note("y's step started once x's passed, on k's claim in its one session %s; the implementer was launched once", k.session)
	l.workStep(c, y)
	l.waitTasks("z running once y's step passed", func(tasks map[string]liveTask) bool { return tasks["z"].state == string(record.TaskRunning) })
	l.tasksNow("once y's step passed")
}

func (l *tasksLive) yWaits(y liveTask, when string) {
	l.t.Helper()
	if y.state != string(record.TaskRunning) || y.wait != string(record.StepWaitAgent) {
		l.t.Fatalf("task y of %s stands %s at its %s %d waiting for %q %s, want running with its step waiting for its agent k, which works x's step (implementers launched %v)",
			l.key, y.state, y.kind, y.position, y.wait, when, l.roleLaunches(claim.RoleImplementer))
	}
	if starts := l.startsOf("y"); starts != 0 {
		l.t.Fatalf("task y of %s has %d step starts %s, want none: its step waits for k", l.key, starts, when)
	}
}

var (
	changeV1 = tasksPlan{order: []string{"a", "g", "k", "z"}, needs: map[string][]string{"g": {"a"}, "k": {"a"}, "z": {"g", "k"}},
		steps: map[string]string{"a": "implementer:a reviewer:ar", "g": "implementer:g tester:gt", "k": "tester:k", "z": "implementer:z reviewer:zr"}}
	changeV2 = tasksPlan{order: []string{"a", "f", "g", "z"}, needs: map[string][]string{"g": {"a"}, "z": {"f", "g"}},
		steps: map[string]string{"a": "implementer:a reviewer:ar", "f": "implementer:f reviewer:fr", "g": "implementer:g reviewer:gr", "z": "implementer:z reviewer:zr"}}
	changeV3 = tasksPlan{order: []string{"a", "f", "g", "z"}, needs: map[string][]string{"g": {"a"}, "z": {"f", "g"}},
		steps: map[string]string{"a": "implementer:a tester:at", "f": "implementer:f reviewer:fr", "g": "implementer:g reviewer:gr", "z": "implementer:z reviewer:zr"}}
	changeV3G = tasksPlan{order: []string{"a", "f", "g", "z"}, needs: map[string][]string{"g": {"a"}, "z": {"f", "g"}},
		steps: map[string]string{"a": "implementer:a reviewer:ar", "f": "implementer:f reviewer:fr", "g": "implementer:g tester:gt", "z": "implementer:z reviewer:zr"}}
)

func (l *tasksLive) laterVersion() {
	l.t.Helper()
	artifact := l.givePlanText(l.planText(changeV1))
	l.tasksNow("at version 1")
	l.openGate(phase.Implementing)
	l.firstStepOf("a")
	l.tasksNow("while a's first step runs")

	version := l.nextVersion(artifact, l.planText(changeV2))
	status, body := l.registerPlan(artifact, version)
	l.note("register_plan of version %d (adds f, changes g, removes k): %d %s", version, status, strings.TrimSpace(body))
	if status != http.StatusOK {
		l.t.Fatalf("register_plan of version %d of %s = %d %s, want 200", version, artifact, status, body)
	}
	l.firstStepOf("f")
	tasks := l.tasksNow("once version 2 was taken")
	if a := tasks["a"]; a.state != string(record.TaskRunning) || a.position != 1 {
		l.t.Fatalf("task a of %s stands %+v after version 2, want running at its step 1", l.key, a)
	}
	if k, held := tasks["k"]; held {
		l.t.Fatalf("the plan of %s holds k after version 2 removed it: %+v", l.key, k)
	}
	if g := tasks["g"]; g.state != string(record.TaskWaiting) {
		l.t.Fatalf("task g of %s stands %+v after version 2, want waiting for a", l.key, g)
	}
	if got := l.stepWords("g"); !slices.Equal(got, strings.Fields(changeV2.steps["g"])) {
		l.t.Fatalf("task g's steps after version 2 are %v, want %s", got, changeV2.steps["g"])
	}
	if starts := l.startsOf("k"); starts != 0 {
		l.t.Fatalf("task k of %s has %d step starts, want none: version 2 removed it before it started", l.key, starts)
	}
	l.note("f runs, g waits with the steps %v, and k is gone and never started", l.stepWords("g"))

	third := l.planText(changeV3)
	if l.control == "v3-changes-g" {
		third = l.planText(changeV3G)
		l.note("control v3-changes-g: version 3 changes only the waiting g, to %s", changeV3G.steps["g"])
	}
	version = l.nextVersion(artifact, third)
	status, body = l.registerPlan(artifact, version)
	l.note("register_plan of version %d: %d %s", version, status, strings.TrimSpace(body))
	running := stepplan.RunningTaskChanged("a")
	want := []api.PlanReason{{Task: running.Task, Reason: running.Reason}}
	if status != http.StatusConflict {
		l.t.Fatalf("register_plan of version %d of %s = %d %s, want 409 PLAN_REFUSED with the one reason %+v", version, artifact, status, body, want)
	}
	var refusal api.PlanRefusal
	decodeInto(l.t, "the refusal of register_plan", body, &refusal)
	if len(refusal.Reasons) == 0 {
		l.nothingRead("the refusal of version %d names no reason: %s", version, body)
	}
	if refusal.Code != "PLAN_REFUSED" || !slices.Equal(refusal.Reasons, want) {
		l.t.Fatalf("register_plan of version %d = %d %s, want 409 PLAN_REFUSED with the one reason %+v", version, status, body, want)
	}
	if got := l.stepWords("a"); !slices.Equal(got, strings.Fields(changeV1.steps["a"])) {
		l.t.Fatalf("task a's steps after version %d was refused are %v, want the steps it started with, %s", version, got, changeV1.steps["a"])
	}
	l.note("version %d was refused with the one reason of a; a keeps the steps %s", version, changeV1.steps["a"])
}

var cycleReason = api.PlanReason{Task: "a", Reason: "task a needs itself: a needs b, b needs a."}

var cyclePlan = tasksPlan{order: []string{"a", "b"}, needs: map[string][]string{"a": {"b"}, "b": {"a"}},
	steps: map[string]string{"a": "implementer reviewer", "b": "implementer reviewer"}}

func (l *tasksLive) cycleRefused() {
	l.t.Helper()
	form := l.controlled("cycle-cut", l.planText(cyclePlan), `{#a needs="`+l.blockRef("b")+`" `, `{#a `)
	status, body := l.registerPlan(l.document("plan.md", form), 1)
	l.note("register_plan of the plan given: %d %s", status, strings.TrimSpace(body))
	if status != http.StatusConflict {
		l.t.Fatalf("register_plan of a plan whose needs form a cycle on %s = %d %s, want 409 PLAN_REFUSED naming the cycle %+v", l.key, status, body, cycleReason)
	}
	var refusal api.PlanRefusal
	decodeInto(l.t, "the refusal of register_plan", body, &refusal)
	if len(refusal.Reasons) == 0 {
		l.nothingRead("the refusal of the plan whose needs form a cycle names no reason: %s", body)
	}
	if refusal.Code != "PLAN_REFUSED" || !slices.Contains(refusal.Reasons, cycleReason) {
		l.t.Fatalf("register_plan of a plan whose needs form a cycle = %d %s, want 409 PLAN_REFUSED holding the reason %+v", status, body, cycleReason)
	}
	if rows := l.planRows(); rows != 0 {
		l.t.Fatalf("the refused plan left %d plan rows on %s, want none", rows, l.key)
	}
	l.note("the plan was refused naming the cycle; %s holds no plan rows", l.key)
}

func liveControlOf(t *testing.T, variable string, controls map[string]string) string {
	t.Helper()
	control := os.Getenv(variable)
	if _, known := controls[control]; control != "" && !known {
		t.Fatalf("%s=%q names no control; the controls are %v", variable, control, slices.Sorted(maps.Keys(controls)))
	}
	return control
}

type liveTasksRun struct {
	*tasksRig
	variable string
	controls map[string]string
	control  string
	unknown  string
	failedAs string
	played   map[string]map[claim.Token]bool
}

func newLiveTasksRun(t *testing.T, proof liveProof, dispatch *scratchDispatch, issues int, boot func(*tasksRig)) *liveTasksRun {
	t.Helper()
	r := newTasksPodRig(t, &proof, false)
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, dispatch, issues, config.Project{}, nil)
	boot(r)
	r.registerArchitects()
	for _, issue := range r.issues {
		architect := r.workerOf(issue.key, claim.RoleArchitect)
		architect.walksSteps.Store(true)
		architect.turnsAtArrival.Store(true)
		r.keepSessionFile(issue.key, architect.session)
	}
	l := &liveTasksRun{tasksRig: r, played: map[string]map[claim.Token]bool{}}
	l.startWalk(r.issues[0].key, false)
	return l
}

func (l *liveTasksRun) announce() {
	if l.control != "" {
		l.note("control %s=%s: the check %s must fail", l.variable, l.control, l.controls[l.control])
	}
}

func (l *liveTasksRun) check(name string, body func()) {
	l.t.Helper()
	started := time.Now()
	passed := false
	fmt.Printf("== %s\n", name)
	defer func() {
		switch {
		case passed || !l.t.Failed():
		case l.failedAs != "":
		case l.unknown != "":
			fmt.Printf("UNKNOWN %s (%ds): %s\n", name, int(time.Since(started).Seconds()), l.unknown)
		default:
			fmt.Printf("FAIL %s (%ds)\n", name, int(time.Since(started).Seconds()))
		}
	}()
	body()
	passed = true
	fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
	if l.control != "" && l.controls[l.control] == name {
		fmt.Printf("FAIL control %s=%s: the check %s passed\n", l.variable, l.control, name)
		l.t.Fatalf("control %s=%s: the check %s passed, and the control must make it fail", l.variable, l.control, name)
	}
}

func (l *liveTasksRun) nothingRead(format string, args ...any) {
	l.t.Helper()
	l.unknown = fmt.Sprintf(format, args...)
	l.t.Fatal("UNKNOWN: " + l.unknown)
}

func (l *liveTasksRun) failAs(name, format string, args ...any) {
	l.t.Helper()
	l.failedAs = name
	fmt.Printf("== %s\n", name)
	l.note(format, args...)
	fmt.Printf("FAIL %s, judged where the walk reached it\n", name)
	l.t.Fatalf("%s: "+format, append([]any{name}, args...)...)
}

func (l *liveTasksRun) controlled(control, form string, pairs ...string) string {
	l.t.Helper()
	if l.control != control {
		return form
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		if n := strings.Count(form, pairs[i]); n != 1 {
			l.t.Fatalf("control %s: the plan holds %q %d times, want once:\n%s", control, pairs[i], n, form)
		}
		form = strings.Replace(form, pairs[i], pairs[i+1], 1)
	}
	l.note("control %s: the plan given is", control)
	for _, line := range strings.Split(strings.TrimSpace(form), "\n") {
		l.note("  %s", line)
	}
	return form
}

func (l *liveTasksRun) startWalk(key string, conflicting bool) {
	l.t.Helper()
	l.on(key)
	r := l.tasksRig
	r.conflicting, r.queue, r.together, r.walked, r.afterStep = conflicting, nil, nil, nil, nil
	r.told, r.firstRunning, r.conflictsAtStart = map[string]toldCopy{}, map[string]map[string]record.TaskState{}, map[string][]string{}
	r.lasts, r.tested, r.changesAsked = map[string]string{}, map[string]string{}, map[string]int{}
	r.repair, r.joinRepaired, r.retroBy, r.done = "", "", "", false
	if l.played[key] == nil {
		l.played[key] = map[claim.Token]bool{}
	}
}

type liveTask struct {
	state, kind, wait, branch string
	position                  int
}

func (l *liveTasksRun) tasks() map[string]liveTask {
	l.t.Helper()
	rows, err := l.st.Pool().Query(context.Background(), `select task, state, running_kind, position, step_wait, branch from plan_tasks
		where issue = $1 and generation = (select max(generation) from plan_tasks where issue = $1)`, l.key)
	if err != nil {
		l.t.Fatalf("read the tasks of %s: %v", l.key, err)
	}
	defer rows.Close()
	tasks := map[string]liveTask{}
	for rows.Next() {
		var id string
		var task liveTask
		if err := rows.Scan(&id, &task.state, &task.kind, &task.position, &task.wait, &task.branch); err != nil {
			l.t.Fatal(err)
		}
		tasks[id] = task
	}
	if err := rows.Err(); err != nil {
		l.t.Fatal(err)
	}
	return tasks
}

func (l *liveTasksRun) tasksNow(when string) map[string]liveTask {
	l.t.Helper()
	tasks := l.tasks()
	if len(tasks) == 0 {
		l.nothingRead("plan_tasks holds no task of %s %s", l.key, when)
	}
	var stands []string
	for _, id := range slices.Sorted(maps.Keys(tasks)) {
		task, at := tasks[id], id+" "+tasks[id].state
		if task.state == string(record.TaskRunning) {
			at += fmt.Sprintf(" at its %s %d", task.kind, task.position)
			if task.wait != string(record.StepWaitNone) {
				at += ", its step waiting for its " + task.wait
			}
		}
		if task.branch != "" {
			at += " on " + task.branch
		}
		stands = append(stands, at)
	}
	l.note("%s %s: %s", l.key, when, strings.Join(stands, "; "))
	return tasks
}

func (l *liveTasksRun) waitTasks(what string, holds func(map[string]liveTask) bool) map[string]liveTask {
	l.t.Helper()
	var tasks map[string]liveTask
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		tasks = l.tasks()
		return holds(tasks)
	}) {
		l.tasksNow("when the wait ended")
		l.t.Fatalf("%s did not hold within %s on %s", what, stepRecordsWait, l.key)
	}
	return tasks
}

func (l *liveTasksRun) blockRef(task string) string {
	return "dispatch://" + l.key + "/artifact/plan-md#b-" + task
}

func (l *liveTasksRun) givePlanText(text string) string {
	l.t.Helper()
	artifact := l.document("plan.md", text)
	status, body := l.registerPlan(artifact, 1)
	if status != http.StatusOK {
		l.t.Fatalf("register_plan of %s's plan = %d %s, want 200", l.key, status, body)
	}
	l.note("register_plan of %s's plan.md version 1: %d", l.key, status)
	return artifact
}

func (l *liveTasksRun) nextVersion(artifact, text string) int {
	l.t.Helper()
	var written struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	l.person(http.MethodPost, "/api/v1/issues/"+l.key+"/artifacts", map[string]string{"name": "plan.md", "content": text}, http.StatusCreated, &written)
	if written.Artifact.ID != artifact || written.Version.Number < 2 {
		l.t.Fatalf("Dispatch answered the upload of a later plan.md on %s with %+v, want a version above 1 of %s", l.key, written, artifact)
	}
	return written.Version.Number
}

func (l *liveTasksRun) stepWords(task string) []string {
	l.t.Helper()
	rows, err := l.st.Pool().Query(context.Background(), `select role || coalesce(':' || nullif(agent_key, ''), '') from plan_steps
		where issue = $1 and task = $2 and generation = (select generation from issues where key = $1) order by position`, l.key, task)
	if err != nil {
		l.t.Fatalf("read the steps of task %s of %s: %v", task, l.key, err)
	}
	defer rows.Close()
	var words []string
	for rows.Next() {
		var word string
		if err := rows.Scan(&word); err != nil {
			l.t.Fatal(err)
		}
		words = append(words, word)
	}
	if err := rows.Err(); err != nil {
		l.t.Fatal(err)
	}
	return words
}

func (l *liveTasksRun) startsOf(task string) int {
	l.t.Helper()
	var starts int
	if err := l.st.Pool().QueryRow(context.Background(), `select count(*) from step_starts where issue = $1 and task = $2`, l.key, task).Scan(&starts); err != nil {
		l.t.Fatalf("count the step starts of task %s of %s: %v", task, l.key, err)
	}
	return starts
}

func (l *liveTasksRun) roleLaunches(role claim.Role) []string {
	var launches []string
	for _, call := range l.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == l.key && call.Spec.Role == role {
			launches = append(launches, string(call.Spec.Claim))
		}
	}
	return launches
}

func (l *liveTasksRun) attachOn() {
	l.t.Helper()
	calls := l.rt.Calls()
	last := map[claim.Token]runtime.SpawnSpec{}
	var order []claim.Token
	for _, call := range calls {
		if (call.Method != "Spawn" && call.Method != "Resume") || call.Spec.Issue != l.key {
			continue
		}
		if _, seen := last[call.Spec.Claim]; !seen {
			order = append(order, call.Spec.Claim)
		}
		last[call.Spec.Claim] = call.Spec
	}
	for _, token := range order {
		spec := last[token]
		c, ok := l.claims[token]
		switch {
		case !ok:
			l.agentOf(spec)
		case c.bootToken == spec.BootToken:
		case l.ended[token]:
			delete(l.ended, token)
			c.closeConn()
			l.agentOf(spec)
		case restartsReviewer(calls, c, spec):
			l.paneAgain(c)
		default:
			l.t.Fatalf("the daemon launched %s again (generation %d) after the rig met its agent", token, spec.Generation)
		}
	}
}

func (l *liveTasksRun) nextPromptOn(what string) (*stepClaimant, shimwire.Prompt) {
	l.t.Helper()
	var got takenPrompt
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		var ok bool
		got, ok = l.promptOn()
		return ok
	}) {
		l.tasksNow("when no agent had been given " + what)
		l.t.Fatalf("no agent of %s was given %s within %s", l.key, what, stepRecordsWait)
	}
	return got.agent, got.prompt
}

func (l *liveTasksRun) promptOn() (takenPrompt, bool) {
	l.t.Helper()
	if len(l.queue) > 0 {
		next := l.queue[0]
		l.queue = l.queue[1:]
		return next, true
	}
	l.attachOn()
	l.observe()
	var tokens []claim.Token
	for token, c := range l.claims {
		if c.issue == l.key {
			tokens = append(tokens, token)
		}
	}
	slices.Sort(tokens)
	for _, token := range tokens {
		select {
		case prompt := <-l.claims[token].prompts:
			got := takenPrompt{agent: l.claims[token], prompt: prompt}
			first, _, _ := strings.Cut(prompt.Message, "\n")
			step, _ := taskStepOf(prompt)
			l.prompts = append(l.prompts, fmt.Sprintf("%s: task %s, %s step %d (%s)", got.agent.token, step.task, step.phase, step.place, first))
			l.observe()
			return got, true
		default:
		}
	}
	return takenPrompt{}, false
}

func (l *liveTasksRun) takeStartsOf(tasks ...string) map[string]takenPrompt {
	l.t.Helper()
	taken := map[string]takenPrompt{}
	var held []takenPrompt
	for len(taken) < len(tasks) {
		c, prompt := l.nextPromptOn("the first steps of tasks " + strings.Join(tasks, ", "))
		step, ok := taskStepOf(prompt)
		if _, dup := taken[step.task]; !ok || step.place != 1 || !slices.Contains(tasks, step.task) || dup {
			held = append(held, takenPrompt{agent: c, prompt: prompt})
			continue
		}
		taken[step.task] = takenPrompt{agent: c, prompt: prompt}
	}
	l.queue = append(held, l.queue...)
	for _, task := range tasks {
		step, _ := taskStepOf(taken[task].prompt)
		l.take(taken[task].agent, taken[task].prompt, step)
		l.played[l.key][taken[task].agent.token] = true
	}
	l.together = l.taskStates()
	return taken
}

func (l *liveTasksRun) nextStepOn(what string) (*stepClaimant, taskStep) {
	l.t.Helper()
	for {
		c, prompt := l.nextPromptOn(what)
		step, ok := taskStepOf(prompt)
		if !ok {
			l.passOver(c, prompt)
			continue
		}
		l.take(c, prompt, step)
		l.played[l.key][c.token] = true
		return c, step
	}
}

func (l *liveTasksRun) firstStepOf(task string) (*stepClaimant, taskStep) {
	l.t.Helper()
	c, step := l.nextStepOn("the first step of task " + task)
	if step.task != task || step.place != 1 {
		l.t.Fatalf("%s was given task %s's %s step %d while the walk waited for the first step of %s: %q", c.token, step.task, step.phase, step.place, task, step.text)
	}
	return c, step
}

func (l *liveTasksRun) walkUntil(what string, stop func(taskStep) bool) (*stepClaimant, taskStep) {
	l.t.Helper()
	for !l.done {
		c, step := l.nextStepOn(what)
		if stop != nil && stop(step) {
			return c, step
		}
		l.workStep(c, step)
	}
	if stop != nil {
		l.t.Fatalf("%s reached done before the walk was given %s", l.key, what)
	}
	return nil, taskStep{}
}

var drainKinds = []string{string(record.OutboxKindSupervise), string(record.OutboxKindTaskBranch), string(record.OutboxKindIssueBranch)}

func (l *liveTasksRun) drainUntil(what string, stop func(taskStep) bool) (*stepClaimant, taskStep, bool) {
	l.t.Helper()
	return l.drainUntilOr(what, stop, nil)
}

func (l *liveTasksRun) drainUntilOr(what string, stop func(taskStep) bool, held func(queued []string)) (*stepClaimant, taskStep, bool) {
	l.t.Helper()
	deadline := time.Now().Add(stepRecordsWait)
	var quiet time.Time
	for !l.done {
		if got, ok := l.promptOn(); ok {
			quiet = time.Time{}
			step, isStep := taskStepOf(got.prompt)
			if !isStep {
				l.passOver(got.agent, got.prompt)
				continue
			}
			l.take(got.agent, got.prompt, step)
			l.played[l.key][got.agent.token] = true
			if stop(step) {
				return got.agent, step, true
			}
			l.workStep(got.agent, step)
			continue
		}
		queued := l.queuedWork()
		switch {
		case len(queued) > 0:
			quiet = time.Time{}
		case quiet.IsZero():
			quiet = time.Now()
		case time.Since(quiet) >= liveSettle:
			l.note("the daemon had no more work for %s while the walk waited for %s: no agent of the issue was given a prompt, and no start, join, launch or delivery of it was on its way, for %s",
				l.key, what, liveSettle)
			return nil, taskStep{}, false
		}
		if time.Now().After(deadline) {
			l.tasksNow("when the drain for " + what + " ended")
			if held != nil {
				held(queued)
			}
			l.t.Fatalf("the daemon still held %v of %s after %s, so its work for the issue never drained while the walk waited for %s",
				queued, l.key, stepRecordsWait, what)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil, taskStep{}, false
}

func (l *liveTasksRun) queuedWork() []string {
	l.t.Helper()
	rows, err := l.st.Pool().Query(context.Background(), `
		select format('%s attempt %s: %s', kind, attempts, last_error) from outbox
			where issue = $1 and kind = any($2) and next_at <= now() + make_interval(secs => $3)
		union all
		select format('%s launching', token) from claims where issue = $1 and state = $4
		union all
		select format('%s owes %s', d.claim_token, d.delivery_id) from pending_task_deliveries d join claims c on c.token = d.claim_token
			where c.issue = $1 and d.confirmed_at is null`,
		l.key, drainKinds, liveSettle.Seconds(), string(supervise.StateLaunching))
	if err != nil {
		l.t.Fatalf("read the work of %s on its way to an agent: %v", l.key, err)
	}
	defer rows.Close()
	var queued []string
	for rows.Next() {
		var work string
		if err := rows.Scan(&work); err != nil {
			l.t.Fatal(err)
		}
		queued = append(queued, work)
	}
	if err := rows.Err(); err != nil {
		l.t.Fatal(err)
	}
	return queued
}

func (l *liveTasksRun) issuePart(issue string) string {
	l.t.Helper()
	part, _, ok := l.tokenOf(issue, claim.RoleArchitect).Cut()
	if !ok {
		l.t.Fatalf("the architect's token of %s names no issue", issue)
	}
	return part
}

func (l *liveTasksRun) onePodOf(issue string, launches []tasksPodLaunch, creates []string, calls []fake.Call) {
	l.t.Helper()
	part := l.issuePart(issue)
	ofIssue := func(token claim.Token) bool {
		of, _, ok := token.Cut()
		return ok && of == part
	}
	sandbox := "sandbox-" + strings.ToLower(issue)
	var pods []string
	for _, created := range creates {
		if name, pod, _ := strings.Cut(created, " "); name == sandbox {
			pods = append(pods, pod)
		}
	}
	launched := map[claim.Token]int{}
	var mine []tasksPodLaunch
	for _, launch := range launches {
		if ofIssue(launch.claim) {
			mine = append(mine, launch)
			launched[launch.claim]++
		}
	}
	restarts := map[claim.Token]int{}
	before := map[claim.Token]runtime.SpawnSpec{}
	for _, call := range calls {
		switch {
		case call.Method == "ReplacePod" || call.Method == "ReplaceIssuePod" || call.Method == "ReplaceRoundPodAtLaunch":
			l.t.Fatalf("Legion asked the runtime for another pod: %s of %s %s", call.Method, call.Issue, call.PodUID)
		case (call.Method == "Spawn" || call.Method == "Resume") && ofIssue(call.Spec.Claim):
			token := call.Spec.Claim
			if from, seen := before[token]; seen && l.claims[token] != nil && reviewerRestart(l.claims[token].session, from, call.Spec) {
				restarts[token]++
			}
			before[token] = call.Spec
		}
	}
	if len(mine) == 0 {
		l.nothingRead("the runtime recorded no launch of %s", issue)
	}
	if len(pods) != 1 {
		l.t.Fatalf("the runtime created the pods %v for %s's Sandbox %s, want its one pod", pods, issue, sandbox)
	}
	pod := pods[0]
	for _, launch := range mine {
		if launch.pod != pod {
			l.t.Fatalf("%s of %s went into %s, not %s's one pod %s", launch.method, launch.claim, launch.pod, issue, pod)
		}
	}
	restarted := 0
	for _, token := range slices.Sorted(maps.Keys(l.played[issue])) {
		if n, want := launched[token], 1+restarts[token]; n != want {
			l.t.Fatalf("%s, which took steps of %s, was launched %d times, want %d: once, and once more for each of its %d restarts as a reviewer at a new head in its session %s, so each step it took, in every task, ran in that one session in %s",
				token, issue, n, want, restarts[token], l.claims[token].session, pod)
		}
		restarted += restarts[token]
	}
	l.note("%s: %d launches of %d claims, each in its one pod %s; each of the %d agents that took a step launched once, and once more for each of the %d restarts of a reviewer at a new head in its session",
		issue, len(mine), len(launched), pod, len(l.played[issue]), restarted)
}
