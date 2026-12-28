//go:build e2e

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
	test        *testing.T
	proof       liveProof
	dispatch    *scratchDispatch
	root        string
	runsControl string
	announced   bool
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

var agentsPlan = tasksPlan{order: []string{"x", "y", "z"}, needs: map[string][]string{"z": {"x", "y"}},
	steps: map[string]string{"x": "implementer:k reviewer", "y": "implementer:k reviewer", "z": "implementer tester"},
	text:  map[string]string{"z": prepareTaskText}}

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
		steps: map[string]string{"a": "implementer:a reviewer:ar", "g": "implementer:g tester:gt", "k": "implementer:ki tester:k", "z": "implementer:z reviewer:zr"}}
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
	r.told, r.firstRunning, r.preparedHeads = map[string]toldCopy{}, map[string]map[string]record.TaskState{}, map[string]string{}
	r.lasts, r.tested, r.changesAsked = map[string]string{}, map[string]string{}, map[string]int{}
	r.conflictedInput, r.joinRepaired, r.retroBy, r.done = "", "", "", false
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
	rows, err := l.st.Pool().Query(context.Background(), `select task, state, running_kind, position, step_wait, branch from retained_tasks
		where issue = $1 and generation = (select max(generation) from retained_tasks where issue = $1)`, l.key)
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
	rows, err := l.st.Pool().Query(context.Background(), `select role || coalesce(':' || nullif(agent_key, ''), '') from retained_roles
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

var drainKinds = []string{string(record.OutboxKindSupervise)}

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
