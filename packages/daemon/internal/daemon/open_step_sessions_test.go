package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// oldSleep and oldBackstop are the defaults of the idle release this release deleted
// (`runtime.kubernetes.idle_release`: idle_minutes 10 and backstop_minutes 60): a pod quiet for
// oldSleep was released and each of its claims stopped, and the released worker of an open phase
// was woken oldBackstop after the release.
const (
	oldSleep    = 10 * time.Minute
	oldBackstop = 60 * time.Minute
)

// R42's three words for a session.
const (
	wordStarting = "starting"
	wordRunning  = "running"
	wordFailed   = "failed to start"
)

var errOneRefusal = errors.New("v-controller refuses this one start")

// Check v-controller (amendment R42). A whole daemon under the Kubernetes runtime's fake, over a
// real Dispatch, runs the example plan, whose tasks a and b run at one time. The test kills the
// process of a's open step and has the pod's launcher refuse the next start once; it leaves every
// agent quiet past the idle release's old sleep and then its old backstop; it has b's implementer
// complete inside a turn of its own, so b's review is ready while that turn is open; and a person
// moves the issue to backlog and back to todo in Dispatch. At each point it reads the issue's
// Dispatch status and the daemon's record of every claim of the issue (`legion claims list`), and
// each open step must have its one agent running.
//
// Its controls, each one patch of scripts/e2e/v-controller.sh: the pod release after the old idle
// minutes put back fails `quiet past the old sleep`; the hand-over gate put back fails `ready task
// in another agent's turn`; and the killed agent stored suspended fails `kill`.
func TestTheDaemonKeepsOneSessionOnEachOpenStep(t *testing.T) {
	t.Parallel()
	w := newOpenStepWalk(t)
	w.giveExamplePlan()
	w.openGate(phase.Implementing)
	starts := w.takeStarts("a", "b")
	bStep, _ := taskStepOf(starts["b"].prompt)
	a, b := starts["a"].agent.token, starts["b"].agent.token
	w.open["a"], w.open["b"] = a, b

	w.point("two tasks at one time", "in_progress", func() {
		if w.together["a"] != record.TaskRunning || w.together["b"] != record.TaskRunning {
			t.Fatalf("two tasks at one time: once the first steps of a and b were both taken the tasks stood %v, want a and b running", w.together)
		}
		if a == b || w.told["a"].dir == w.told["b"].dir {
			t.Fatalf("two tasks at one time: a's first step went to %s in %s and b's to %s in %s, want two agents in two directories",
				a, w.told["a"].dir, b, w.told["b"].dir)
		}
		if _, creates := w.podLaunches(); len(creates) != 1 {
			t.Fatalf("two tasks at one time: the runtime created the pods %v, want the issue's one", creates)
		}
	})
	w.claims[b].endTurn()
	w.claims[b].waitState(supervise.StateIdle)

	var killed api.OperatorClaim
	launchesBefore := 0
	w.point("kill", "in_progress", func() {
		killed = w.d.claim(a)
		if killed.Locator == nil {
			t.Fatalf("kill: %s records no process to kill: %s", a, recordText(killed))
		}
		bBefore := w.d.claim(b)
		launchesBefore = w.launchCount(a, "Resume")
		mark := len(w.rt.Calls())
		w.pod.refuseNextStart(a, errOneRefusal)
		w.ended[a] = true
		w.claims[a].closeConn()
		w.rt.Emit(runtime.Observation{Locator: *killed.Locator, Kind: runtime.Gone, At: w.clock.Now(), Detail: "v-controller killed the agent's process"})
		if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool { return w.refusedStartOf(a) }) {
			t.Fatalf("kill: the daemon made no start of %s within %s after its process died on the open step of task a; it records %s",
				a, stepRecordsWait, recordText(w.d.claim(a)))
		}
		var held api.OperatorClaim
		if !testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool {
			held = w.d.claim(a)
			word, _ := sessionWord(held)
			return word == wordFailed && strings.Contains(held.LastStartFailure, errOneRefusal.Error())
		}) {
			t.Fatalf("kill: the daemon records %s once the pod refused its start, want it %s with the refusal: %s", a, wordFailed, recordText(held))
		}
		if now := w.d.claim(b); now.Locator == nil || bBefore.Locator == nil || now.Locator.Incarnation != bBefore.Locator.Incarnation {
			t.Fatalf("kill: %s on the open step of task b left its process %s: the daemon records it %s", b, incarnationOf(bBefore), recordText(now))
		}
		if launched := w.launchesOf(mark, b); len(launched) > 0 {
			t.Fatalf("kill: the runtime started %s on the open step of task b again: %v", b, launched)
		}
		w.eachOpenStepHasItsAgent("kill", false)
	})

	w.point("start again", "in_progress", func() {
		if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool { return w.launchCount(a, "Resume") > launchesBefore }) {
			t.Fatalf("start again: the daemon resumed %s no session within %s of the refused start; it records %s", a, stepRecordsWait, recordText(w.d.claim(a)))
		}
		if resumed := resumedSession(lastLaunch(t, w.rt, a)); resumed != killed.Session {
			t.Fatalf("start again: the daemon started %s in session %q, want its session %s", a, resumed, killed.Session)
		}
		c, step := w.nextStep("task a's step again")
		if c.token != a || step.task != "a" || step.phase != string(phase.Implementing) || step.place != 1 {
			t.Fatalf("start again: %s was given task %s, %s step %d, want %s given task a's first step again", c.token, step.task, step.phase, step.place, a)
		}
		held := w.d.claim(a)
		if word, _ := sessionWord(held); word != wordRunning || held.Locator == nil || held.Locator.Incarnation == killed.Locator.Incarnation ||
			held.Session != killed.Session || held.LastStartFailure != "" {
			t.Fatalf("start again: the daemon records %s, want it running in a new process in session %s with no start failure", recordText(held), killed.Session)
		}
		w.eachOpenStepHasItsAgent("start again", true)
	})
	w.claims[a].endTurn()
	w.claims[a].waitState(supervise.StateIdle)
	w.settle("start again")

	quietSince := w.quietSince()
	incarnations := w.incarnations()
	w.point("quiet past the old sleep", "in_progress", func() {
		mark := len(w.rt.Calls())
		w.quietUntil("quiet past the old sleep", quietSince, oldSleep+time.Minute)
		w.watch(func() { w.keptRunning("quiet past the old sleep", incarnations) })
		if stops := w.stopsAndStarts(mark, "Suspend", "Release", "Spawn", "Resume"); len(stops) > 0 {
			t.Fatalf("quiet past the old sleep: the runtime stopped or started claims of %s once the clock passed the old sleep: %v", w.key, stops)
		}
		w.eachOpenStepHasItsAgent("quiet past the old sleep", true)
	})

	w.point("quiet past the old backstop", "in_progress", func() {
		mark := len(w.rt.Calls())
		w.quietUntil("quiet past the old backstop", quietSince, oldSleep+oldBackstop+time.Minute)
		w.settle("quiet past the old backstop")
		w.watch(func() { w.keptRunning("quiet past the old backstop", incarnations) })
		if starts := w.stopsAndStarts(mark, "Spawn", "Resume"); len(starts) > 0 {
			t.Fatalf("quiet past the old backstop: the runtime started claims of %s once the clock passed the old backstop: %v", w.key, starts)
		}
		w.eachOpenStepHasItsAgent("quiet past the old backstop", true)
	})

	var reviewer claim.Token
	w.point("ready task in another agent's turn", "in_progress", func() {
		implementer := w.claims[b]
		w.openOwnTurn(implementer)
		w.held[b] = true
		w.implement(implementer, bStep)
		reviewer = w.awaitNewLaunch("ready task in another agent's turn", claim.RoleReviewer)
		readyAt := time.Now()
		prompt, told := w.claims[reviewer].receiveWithin(10*time.Second, func(c *stepClaimant) {
			t.Fatalf("ready task in another agent's turn: the daemon launched %s again before its first task reached it: %s", c.token, recordText(w.d.claim(c.token)))
		})
		if !told {
			t.Fatalf("ready task in another agent's turn: the first task of %s (task b's review) did not reach it within 10s of its ready while %s was in a turn; the daemon records %s and %s",
				reviewer, b, recordText(w.d.claim(reviewer)), recordText(w.d.claim(b)))
		}
		if state := w.d.claim(b).State; state != string(supervise.StateWorking) {
			t.Fatalf("UNKNOWN ready task: %s left its turn before the task arrived (it is %s), so the task waited for no turn", b, state)
		}
		w.note("the first task of %s reached it %s after its ready, while %s was in its own turn", reviewer, time.Since(readyAt).Round(time.Millisecond), b)
		step, ok := taskStepOf(prompt)
		if !ok || step.task != "b" || step.phase != string(phase.Reviewing) || step.place != 2 {
			first, _, _ := strings.Cut(prompt.Message, "\n")
			t.Fatalf("ready task in another agent's turn: the first task of %s is %q, want task b's review at its step 2", reviewer, first)
		}
		w.take(w.claims[reviewer], prompt, step)
		w.claims[reviewer].endTurn()
		w.closeOwnTurn(implementer)
		delete(w.held, b)
		w.open["b"] = reviewer
		w.settle("ready task in another agent's turn")
		w.eachOpenStepHasItsAgent("ready task in another agent's turn", true)
	})

	var paused map[claim.Token]string
	var generation uint64
	w.point("backlog", "backlog", func() {
		w.pod.ScriptSavedWork(w.key, []shimwire.SavedRef{{Ref: "refs/heads/legion-saved/" + w.key + "/" + strings.ToLower(w.key), Commit: strings.Repeat("a", 40)}})
		paused = w.sessions()
		generation = readIssue(t, w.st.Pool(), w.key).Generation
		movedByPerson(t, w.dispatch.base, w.key, "backlog")
		var issue *record.Issue
		if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool {
			issue = readIssue(t, w.st.Pool(), w.key)
			return issue.Backlog != nil && issue.Backlog.SavedAt != nil && !w.anyProcess()
		}) {
			t.Fatalf("backlog: within %s of the person's move the daemon records the pause %+v and the claims %v, want a saved pause and no process of %s",
				stepRecordsWait, issue.Backlog, w.recordTexts(), w.key)
		}
		mark := len(w.rt.Calls())
		// The slot comes back once the paused issue's pod is gone with nothing unsaved, a step after
		// the save is recorded and the agents stop, so it is waited for; a slot that never comes back
		// still fails here.
		if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool { return !slotHeld(t, w.st.Pool(), w.key) }) {
			t.Fatalf("backlog: %s still holds its admission slot %s after its work was saved", w.key, stepRecordsWait)
		}
		w.watch(func() {
			if w.anyProcess() {
				t.Fatalf("backlog: a claim of %s in backlog records a process: %v", w.key, w.recordTexts())
			}
		})
		if starts := w.stopsAndStarts(mark, "Spawn", "Resume"); len(starts) > 0 {
			t.Fatalf("backlog: the runtime started claims of %s in backlog: %v", w.key, starts)
		}
		for _, c := range w.records() {
			if c.Session != paused[c.Token] {
				t.Fatalf("backlog: %s left its session %s: the daemon records it %s", c.Token, paused[c.Token], recordText(c))
			}
			if word, _ := sessionWord(c); word == wordFailed {
				t.Fatalf("backlog: the daemon records %s %s", recordText(c), wordFailed)
			}
		}
	})

	w.point("todo", "in_progress", func() {
		mark := len(w.rt.Calls())
		for token, c := range w.claims {
			if c.issue == w.key {
				w.ended[token] = true
			}
		}
		movedByPerson(t, w.dispatch.base, w.key, "todo")
		if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool {
			w.attach()
			w.passOverPrompts("todo")
			return scratchIssueOf(t, w.dispatch.base, w.key).Status == "in_progress" && w.openStepsRun()
		}) {
			t.Fatalf("todo: within %s of the person's move Dispatch shows %s and the daemon records %v, want in_progress and the agent of each open step running",
				stepRecordsWait, scratchIssueOf(t, w.dispatch.base, w.key).Status, w.recordTexts())
		}
		w.settle("todo")
		for _, token := range w.launchedSince(mark) {
			if _, known := paused[token]; !known {
				t.Fatalf("todo: the daemon launched a new claim %s of %s, want the paused claims back", token, w.key)
			}
		}
		for _, task := range []string{"a", "b"} {
			token := w.open[task]
			if resumed := resumedSession(lastLaunch(t, w.rt, token)); resumed != paused[token] {
				t.Fatalf("todo: the daemon started %s on the open step of task %s in session %q, want its session %s", token, task, resumed, paused[token])
			}
		}
		if !lastLaunch(t, w.rt, a).RestoreSavedWork {
			t.Fatalf("todo: the relaunch of %s does not ask for the work the backlog saved", a)
		}
		if got := readIssue(t, w.st.Pool(), w.key).Generation; got != generation {
			t.Fatalf("todo: %s stands at generation %d, want %d, the generation it was paused at", w.key, got, generation)
		}
		if !slotHeld(t, w.st.Pool(), w.key) {
			t.Fatalf("todo: %s holds no admission slot once it is back", w.key)
		}
		w.eachOpenStepHasItsAgent("todo", true)
	})
}

// openStepWalk is the check's walk over the tasks rig: the clock it moves, the pod passes it
// counts, the claim of each task's open step, and the claims the test holds in a turn of their own.
type openStepWalk struct {
	*tasksRig
	clock  *openStepClock
	passes *podPassCounter
	open   map[string]claim.Token
	held   map[claim.Token]bool
}

// newOpenStepWalk boots the tasks rig with Dispatch's events on the daemon's broker, over a
// runtime the pod pass runs over, on one clock for the whole daemon. The pod pass is fast and the
// sweep runs each second, so a wait for passes begun after a jump of the clock is seconds long. The
// silence bound is production's: it is the kept path that sends a quiet worker its task again.
func newOpenStepWalk(t *testing.T) *openStepWalk {
	t.Helper()
	w := &openStepWalk{clock: newOpenStepClock(t), passes: &podPassCounter{}, open: map[string]claim.Token{}, held: map[claim.Token]bool{}}
	w.tasksRig = newTasksRigWith(t, tasksRigOptions{dispatchEvents: true, podPass: true, clock: w.clock, silence: 30 * time.Minute,
		tune: func(o *overrides) {
			o.idleTick = 200 * time.Millisecond
			o.orphanSweep = time.Second
			o.storeTracer = w.passes
		}})
	// The daemon's whole log is the evidence that a control's mutated code ran
	// (scripts/e2e/v-controller.sh); diagnose prints only its end.
	t.Cleanup(func() {
		if dir := os.Getenv("LEGION_GO_JOB_ARTIFACTS"); dir != "" {
			if err := os.WriteFile(filepath.Join(dir, "v-controller-daemon.log"), []byte(w.logs.String()), 0o644); err != nil {
				t.Errorf("keep the daemon's log: %v", err)
			}
		}
	})
	if !testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool { return w.passes.count() > 0 }) {
		t.Fatal("UNKNOWN pod pass: no pod pass ran within 30s of the boot, so a quiet-period check cannot see a release")
	}
	return w
}

// point runs one point between its `== name` and `ok name` lines, then reads the issue's Dispatch
// status and the daemon's record of every claim of the issue and prints them under it. Each
// failure of a point starts with its name, which is how a control's run is read.
func (w *openStepWalk) point(name, status string, body func()) {
	w.t.Helper()
	w.step(name, func() {
		body()
		shows := scratchIssueOf(w.t, w.dispatch.base, w.key).Status
		w.note("%s Dispatch status %s", w.key, shows)
		records := w.records()
		for _, c := range records {
			w.note("%s", recordText(c))
		}
		if shows != status {
			w.t.Fatalf("%s: Dispatch shows %s %s, want %s", name, w.key, shows, status)
		}
		for _, c := range records {
			if _, ok := sessionWord(c); !ok {
				w.t.Fatalf("%s: the daemon records %s, which is none of %s, %s and %s", name, recordText(c), wordStarting, wordRunning, wordFailed)
			}
		}
	})
}

// sessionWord is R42's word for the daemon's record of a session, and false for a record that is
// none of the three. A process the daemon itself stopped with the session kept stands suspended by
// the daemon until the cores integration's projection reads it queued, which is starting.
func sessionWord(c api.OperatorClaim) (string, bool) {
	switch supervise.ClaimState(c.State) {
	case supervise.StateQueued, supervise.StateLaunching, supervise.StateShimConnected, supervise.StateRegistered:
		if c.LastStartFailure != "" {
			return wordFailed, true
		}
		return wordStarting, true
	case supervise.StateFailed:
		return wordFailed, true
	case supervise.StateReady, supervise.StateWorking, supervise.StateIdle:
		return wordRunning, true
	case supervise.StateSuspended:
		if c.SuspendedBy == string(supervise.SuspendedByDaemon) && c.Locator == nil {
			return wordStarting, true
		}
	}
	return "", false
}

// recordText is one claim's record as a point prints it.
func recordText(c api.OperatorClaim) string {
	word, ok := sessionWord(c)
	if !ok {
		word = "no word"
	}
	return fmt.Sprintf("%s %s (state %s, suspendedBy %q, process %s, session %s, lastStartFailure %q)",
		c.Token, word, c.State, c.SuspendedBy, incarnationOf(c), c.Session, c.LastStartFailure)
}

// incarnationOf is the process a claim records, "none" where it records none.
func incarnationOf(c api.OperatorClaim) string {
	if c.Locator == nil {
		return "none"
	}
	return c.Locator.Incarnation
}

// records is the daemon's record of each claim of the issue, by token.
func (w *openStepWalk) records() []api.OperatorClaim {
	w.t.Helper()
	records := slices.DeleteFunc(w.d.claims(), func(c api.OperatorClaim) bool { return c.Issue != w.key })
	slices.SortFunc(records, func(x, y api.OperatorClaim) int { return strings.Compare(string(x.Token), string(y.Token)) })
	return records
}

func (w *openStepWalk) recordTexts() []string {
	w.t.Helper()
	var texts []string
	for _, c := range w.records() {
		texts = append(texts, recordText(c))
	}
	return texts
}

// eachOpenStepHasItsAgent holds that the tasks with an open run are a and b, and that the agent the
// walk gave each open step has a record, running with a process where run is set.
func (w *openStepWalk) eachOpenStepHasItsAgent(name string, run bool) {
	w.t.Helper()
	var openTasks []string
	for task, row := range w.taskRows() {
		if row.open {
			openTasks = append(openTasks, task)
		}
	}
	slices.Sort(openTasks)
	if !slices.Equal(openTasks, []string{"a", "b"}) {
		w.t.Fatalf("%s: the tasks with an open run are %v, want a and b", name, openTasks)
	}
	records := w.records()
	for _, task := range openTasks {
		token := w.open[task]
		i := slices.IndexFunc(records, func(c api.OperatorClaim) bool { return c.Token == token })
		if i < 0 {
			w.t.Fatalf("%s: the daemon records no claim %s of the open step of task %s", name, token, task)
		}
		if word, _ := sessionWord(records[i]); run && (word != wordRunning || records[i].Locator == nil) {
			w.t.Fatalf("%s: %s on the open step of task %s is not running: the daemon records it %s", name, token, task, recordText(records[i]))
		}
	}
}

// openStepsRun is eachOpenStepHasItsAgent's rule as a reading, for a wait.
func (w *openStepWalk) openStepsRun() bool {
	w.t.Helper()
	records := w.records()
	for _, task := range []string{"a", "b"} {
		i := slices.IndexFunc(records, func(c api.OperatorClaim) bool { return c.Token == w.open[task] })
		if i < 0 {
			return false
		}
		if word, _ := sessionWord(records[i]); word != wordRunning || records[i].Locator == nil {
			return false
		}
	}
	return true
}

// keptRunning holds that each claim of incarnations still runs in its process, the open steps' agents
// first, so the sentence of a fault that stops every claim names an open step.
func (w *openStepWalk) keptRunning(name string, incarnations map[claim.Token]string) {
	w.t.Helper()
	records := w.records()
	var tokens []claim.Token
	for _, task := range []string{"a", "b"} {
		tokens = append(tokens, w.open[task])
	}
	others := slices.Sorted(func(yield func(claim.Token) bool) {
		for token := range incarnations {
			if !slices.Contains(tokens, token) && !yield(token) {
				return
			}
		}
	})
	for _, token := range append(tokens, others...) {
		i := slices.IndexFunc(records, func(c api.OperatorClaim) bool { return c.Token == token })
		if i < 0 {
			w.t.Fatalf("%s: the daemon records no claim %s", name, token)
		}
		on := ""
		for task, of := range w.open {
			if of == token {
				on = " on the open step of task " + task
			}
		}
		if word, _ := sessionWord(records[i]); word != wordRunning || incarnationOf(records[i]) != incarnations[token] {
			w.t.Fatalf("%s: %s%s is not running in its process %s: the daemon records it %s", name, token, on, incarnations[token], recordText(records[i]))
		}
	}
}

// incarnations is the process each claim of the issue records now.
func (w *openStepWalk) incarnations() map[claim.Token]string {
	w.t.Helper()
	held := map[claim.Token]string{}
	for _, c := range w.records() {
		held[c.Token] = incarnationOf(c)
	}
	return held
}

// sessions is the session each claim of the issue records now.
func (w *openStepWalk) sessions() map[claim.Token]string {
	w.t.Helper()
	held := map[claim.Token]string{}
	for _, c := range w.records() {
		held[c.Token] = c.Session
	}
	return held
}

// anyProcess says whether a claim of the issue records a process.
func (w *openStepWalk) anyProcess() bool {
	w.t.Helper()
	return slices.ContainsFunc(w.records(), func(c api.OperatorClaim) bool { return c.Locator != nil })
}

// quietSince is the latest moment a claim of the issue began or ended a turn or said it was ready,
// on the daemon's clock: the start of the quiet the old idle release measured.
func (w *openStepWalk) quietSince() time.Time {
	w.t.Helper()
	var since time.Time
	for _, c := range w.records() {
		for _, at := range []*time.Time{c.LastTurnStart, c.LastTurnEnd, c.LastReady} {
			if at != nil && at.After(since) {
				since = *at
			}
		}
	}
	if since.IsZero() {
		w.t.Fatalf("no claim of %s records a turn or a ready, so the quiet has no start", w.key)
	}
	return since
}

// quietUntil moves the daemon's clock to quiet past since, and waits for two pod passes and two
// sweeps begun after the move: a pass that began before it may have read the moment before.
func (w *openStepWalk) quietUntil(name string, since time.Time, quiet time.Duration) {
	w.t.Helper()
	at := since.Add(quiet)
	w.clock.jumpTo(at)
	passes, sweeps := w.passes.count(), len(w.rt.CallsOf("ReconcileOrphans"))
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool { return w.passes.count() >= passes+2 }) {
		w.t.Fatalf("UNKNOWN pod pass at %s: no two pod passes began within 30s of the clock's move to %s, so a quiet-period check cannot see a release", name, at.Format(time.RFC3339))
	}
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool { return len(w.rt.CallsOf("ReconcileOrphans")) >= sweeps+2 }) {
		w.t.Fatalf("%s: no two sweeps began within 30s of the clock's move to %s", name, at.Format(time.RFC3339))
	}
	w.note("the daemon's clock moved to %s, %s after the last turn or ready; %d pod passes and %d sweeps began since",
		at.Format(time.RFC3339), quiet, w.passes.count()-passes, len(w.rt.CallsOf("ReconcileOrphans"))-sweeps)
}

// watch runs check for liveSettle: what a point must not see can land after the read that would
// otherwise end it.
func (w *openStepWalk) watch(check func()) {
	for end := time.Now().Add(liveSettle); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		check()
	}
	check()
}

// stopsAndStarts is each call of methods the runtime recorded, after the first mark, of a claim of
// the issue.
func (w *openStepWalk) stopsAndStarts(mark int, methods ...string) []string {
	w.t.Helper()
	ofIssue := w.sessions()
	var seen []string
	for _, call := range w.rt.Calls()[mark:] {
		if !slices.Contains(methods, call.Method) {
			continue
		}
		var of claim.Token
		switch call.Method {
		case "Spawn", "Resume":
			of = call.Spec.Claim
		case "Suspend":
			of = call.Locator.Claim
		case "Release":
			of = call.Released.Claim
		}
		if _, ok := ofIssue[of]; ok {
			seen = append(seen, call.Method+" "+string(of))
		}
	}
	return seen
}

// launchesOf is each launch of token the runtime recorded after its first mark calls.
func (w *openStepWalk) launchesOf(mark int, token claim.Token) []string {
	var launched []string
	for _, call := range w.rt.Calls()[mark:] {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			launched = append(launched, fmt.Sprintf("%s generation %d", call.Method, call.Spec.Generation))
		}
	}
	return launched
}

// launchedSince is each claim of the issue the runtime launched after its first mark calls.
func (w *openStepWalk) launchedSince(mark int) []claim.Token {
	var launched []claim.Token
	for _, call := range w.rt.Calls()[mark:] {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == w.key && !slices.Contains(launched, call.Spec.Claim) {
			launched = append(launched, call.Spec.Claim)
		}
	}
	return launched
}

// refusedStartOf says whether the pod's launcher refused a start of token.
func (w *openStepWalk) refusedStartOf(token claim.Token) bool {
	w.pod.mu.Lock()
	defer w.pod.mu.Unlock()
	return slices.ContainsFunc(w.pod.refusedStarts, func(start string) bool { return strings.HasPrefix(start, string(token)+" ") })
}

// awaitNewLaunch waits for the daemon's launch of a claim of role on the issue that the rig plays
// none of yet, and meets it (attach): its pane registers and says it is ready.
func (w *openStepWalk) awaitNewLaunch(name string, role claim.Role) claim.Token {
	w.t.Helper()
	var token claim.Token
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		for _, call := range w.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == w.key && call.Spec.Role == role {
				if _, played := w.claims[call.Spec.Claim]; !played {
					token = call.Spec.Claim
					return true
				}
			}
		}
		return false
	}) {
		w.t.Fatalf("%s: the daemon launched no %s of %s within %s; it records %v", name, role, w.key, stepRecordsWait, w.recordTexts())
	}
	w.attach()
	return token
}

// openOwnTurn is c's agent beginning a turn of its own, as from its own reminder, which the test
// holds open until closeOwnTurn.
func (w *openStepWalk) openOwnTurn(c *stepClaimant) {
	w.t.Helper()
	c.send(shimwire.AgentStart{})
	c.waitState(supervise.StateWorking)
}

// closeOwnTurn ends the turn openOwnTurn began, its report before its agent_end, as Oh My Pi ends
// one.
func (w *openStepWalk) closeOwnTurn(c *stepClaimant) {
	w.t.Helper()
	c.mu.Lock()
	sh := c.sh
	c.mu.Unlock()
	c.reportActivity(w.d, sh, claim.BackgroundWork{})
	c.send(shimwire.AgentEnd{})
	c.waitState(supervise.StateIdle)
}

// settle passes over every prompt an agent of the issue holds, and returns once for liveSettle no
// prompt came and no claim of the issue but one the test holds was working: an agent in a turn
// makes a quiet check meaningless. A prompt that tells a step of a task must tell that agent's own
// open step again; the daemon sends a quiet worker its task again past the silence bound.
func (w *openStepWalk) settle(name string) {
	w.t.Helper()
	quietFrom := time.Now()
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		if w.passOverPrompts(name) || w.working() {
			quietFrom = time.Now()
		}
		return time.Since(quietFrom) >= liveSettle
	}) {
		w.t.Fatalf("%s: the agents of %s did not settle within %s: %v", name, w.key, stepRecordsWait, w.recordTexts())
	}
}

// passOverPrompts passes over each prompt waiting for the walk, and says whether there was one.
func (w *openStepWalk) passOverPrompts(name string) bool {
	w.t.Helper()
	passed := false
	queued := w.queue
	w.queue = nil
	for _, held := range queued {
		if w.claims[held.agent.token] != held.agent {
			w.note("dropped a prompt to %s, whose pane has ended: %s", held.agent.token, openStepFirstLine(held.prompt))
			continue
		}
		w.passOverOne(name, held.agent, held.prompt)
		passed = true
	}
	tokens := slices.Sorted(func(yield func(claim.Token) bool) {
		for token := range w.claims {
			if !yield(token) {
				return
			}
		}
	})
	for _, token := range tokens {
		c := w.claims[token]
		for {
			select {
			case prompt := <-c.prompts:
				w.passOverOne(name, c, prompt)
				passed = true
				continue
			default:
			}
			break
		}
	}
	return passed
}

// passOverOne passes over prompt to c, which may tell only c's own open step.
func (w *openStepWalk) passOverOne(name string, c *stepClaimant, prompt shimwire.Prompt) {
	w.t.Helper()
	if step, ok := taskStepOf(prompt); ok && w.open[step.task] != c.token {
		w.t.Fatalf("%s: %s was given task %s, %s step %d, which is not its open step: %s", name, c.token, step.task, step.phase, step.place, openStepFirstLine(prompt))
	}
	w.note("%s passed over: %s", c.token, openStepFirstLine(prompt))
	w.passOver(c, prompt)
}

func openStepFirstLine(prompt shimwire.Prompt) string {
	first, _, _ := strings.Cut(prompt.Message, "\n")
	return first
}

// working says whether a claim of the issue the test does not hold is working.
func (w *openStepWalk) working() bool {
	w.t.Helper()
	return slices.ContainsFunc(w.records(), func(c api.OperatorClaim) bool {
		return c.State == string(supervise.StateWorking) && !w.held[c.Token]
	})
}

// openStepClock is every clock the daemon reads (overrides.clock), behind the wall clock by a shift
// a jump moves. It starts behind by more than the two jumps together: the engine stamps the rows
// it queues on this clock, and the outbox judges a row due by the wall clock, so a clock ahead of
// the wall would leave each row queued after a jump waiting that far. Its timers fire on their own
// at their moment, since the pod's start gate and a relaunch's backoff wait on them, and a jump
// fires every timer it passes.
type openStepClock struct {
	t      *testing.T
	mu     sync.Mutex
	shift  time.Duration
	timers map[*openStepTimer]bool
}

type openStepTimer struct {
	clock *openStepClock
	due   time.Time
	f     func()
	wall  *time.Timer
	done  bool
}

func newOpenStepClock(t *testing.T) *openStepClock {
	return &openStepClock{t: t, shift: -(oldSleep + oldBackstop + 10*time.Minute), timers: map[*openStepTimer]bool{}}
}

func (c *openStepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.shift)
}

func (c *openStepClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	return c.At(c.Now().Add(d), f)
}

func (c *openStepClock) At(due time.Time, f func()) supervise.Cancel {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &openStepTimer{clock: c, due: due, f: f}
	c.timers[timer] = true
	timer.wall = time.AfterFunc(due.Sub(time.Now().Add(c.shift)), timer.fire)
	return timer
}

func (c *openStepClock) Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// jumpTo moves the clock to at, fires each timer due by then and moves the wall timer of each
// other to its moment. It refuses a move back, and one within a minute of the wall clock.
func (c *openStepClock) jumpTo(at time.Time) {
	c.t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	wall := time.Now()
	if !at.After(wall.Add(c.shift)) || at.After(wall.Add(-time.Minute)) {
		c.t.Fatalf("the test clock cannot jump from %s to %s with the wall clock at %s", wall.Add(c.shift).Format(time.RFC3339), at.Format(time.RFC3339), wall.Format(time.RFC3339))
	}
	c.shift = at.Sub(wall)
	for timer := range c.timers {
		if timer.due.After(at) {
			timer.wall.Reset(timer.due.Sub(at))
			continue
		}
		timer.wall.Stop()
		go timer.fire()
	}
}

func (t *openStepTimer) fire() {
	c := t.clock
	c.mu.Lock()
	if t.done {
		c.mu.Unlock()
		return
	}
	t.done = true
	delete(c.timers, t)
	c.mu.Unlock()
	t.f()
}

func (t *openStepTimer) Stop() bool {
	c := t.clock
	c.mu.Lock()
	defer c.mu.Unlock()
	if t.done {
		return false
	}
	t.done = true
	delete(c.timers, t)
	t.wall.Stop()
	return true
}

// podPassCounter counts the daemon's pod passes by the first statement of each, the list of pods
// of issues that left the workflow (store.LeftPods, which closeLeftPods reads first).
type podPassCounter struct{ passes atomic.Int64 }

func (p *podPassCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.Contains(q.SQL, "i.phase = 'done' and i.status = any($2)") {
		p.passes.Add(1)
	}
	return ctx
}

func (*podPassCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (p *podPassCounter) count() int64 { return p.passes.Load() }
