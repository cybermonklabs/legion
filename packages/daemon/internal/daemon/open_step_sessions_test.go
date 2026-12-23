package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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

const (
	oldSleep    = 10 * time.Minute
	oldBackstop = 60 * time.Minute
)

const wordRunning = "running"

var errOneRefusal = errors.New("v-controller refuses this one start")

// Check v-controller (amendment R42). A whole daemon under the Kubernetes runtime's fake, over a
// real Dispatch, runs the example plan, whose tasks a and b run at one time. The test kills the
// process of a's open step and has the pod's launcher refuse the next start once; it leaves every
// agent quiet past the idle release's old sleep and then its old backstop; and it has b's
// implementer complete inside a turn of its own, so b's review is ready while that turn is open. At
// each point it reads the issue's Dispatch status and the daemon's record of every claim of the
// issue (`legion claims list`), and each open step must have its one agent running.
//
// A person's move of the issue to backlog and back to todo is not walked here. That return at the
// same generation, with the agents of the open steps back on their sessions, is Agents B's
// (#11585), and B's tests carry those two points: this test's base re-admits such a root as a new
// generation (workflow's leave, admit's readmit).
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
		release := w.clock.holdSleepsAfter(func() bool { return w.refusedStartOf(a) })
		defer release()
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
			return strings.Contains(held.LastStartFailure, errOneRefusal.Error()) &&
				(held.State == "starting" || held.State == "failed to start")
		}) {
			t.Fatalf("kill: the daemon records %s once the pod refused its start, want that failure recorded: %s", a, recordText(held))
		}
		if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool { return w.clock.sleepsHeld() > 0 }) {
			t.Fatalf("UNKNOWN kill: the retry of the refused start of %s waited no backoff on the daemon's clock within %s, so the test held nothing and the failure read above could have raced the retry", a, stepRecordsWait)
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
		if held.State != wordRunning || held.Locator == nil || held.Locator.Incarnation == killed.Locator.Incarnation ||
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
		until, done := w.passesRun()
		w.watch("quiet past the old sleep", until, done, func() { w.keptRunning("quiet past the old sleep", incarnations) })
		if stops := w.stopsAndStarts(mark, "Stop", "Release", "Spawn", "Resume"); len(stops) > 0 {
			t.Fatalf("quiet past the old sleep: the runtime stopped or started claims of %s once the clock passed the old sleep: %v", w.key, stops)
		}
		w.eachOpenStepHasItsAgent("quiet past the old sleep", true)
	})

	w.point("quiet past the old backstop", "in_progress", func() {
		mark := len(w.rt.Calls())
		w.quietUntil("quiet past the old backstop", quietSince, oldSleep+oldBackstop+time.Minute)
		w.settle("quiet past the old backstop")
		until, done := w.passesRun()
		w.watch("quiet past the old backstop", until, done, func() { w.keptRunning("quiet past the old backstop", incarnations) })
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
		if !w.anyClaimInTurn(func(token claim.Token) bool { return token == b }) {
			t.Fatalf("UNKNOWN ready task: %s left its turn before the task arrived, so the task waited for no turn", b)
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
}

type openStepWalk struct {
	*tasksRig
	clock  *openStepClock
	passes *podPassCounter
	open   map[string]claim.Token
	held   map[claim.Token]bool
}

func newOpenStepWalk(t *testing.T) *openStepWalk {
	t.Helper()
	w := &openStepWalk{clock: newOpenStepClock(t), passes: &podPassCounter{}, open: map[string]claim.Token{}, held: map[claim.Token]bool{}}
	w.tasksRig = newTasksRigWith(t, tasksRigOptions{dispatchEvents: true, podPass: true, clock: w.clock, silence: 30 * time.Minute,
		tune: func(o *overrides) {
			o.idleTick = 200 * time.Millisecond
			o.orphanSweep = time.Second
			o.storeTracer = w.passes
		}})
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
			switch c.State {
			case "queued", "starting", "running", "failed to start":
			default:
				w.t.Fatalf("%s: the daemon records %s, which has no claim lifecycle word", name, recordText(c))
			}
		}
	})
}

func recordText(c api.OperatorClaim) string {
	return fmt.Sprintf("%s %s (process %s, session %s, lastStartFailure %q)",
		c.Token, c.State, incarnationOf(c), c.Session, c.LastStartFailure)
}

func incarnationOf(c api.OperatorClaim) string {
	if c.Locator == nil {
		return "none"
	}
	return c.Locator.Incarnation
}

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
		if run && (records[i].State != wordRunning || records[i].Locator == nil) {
			w.t.Fatalf("%s: %s on the open step of task %s is not running: the daemon records it %s", name, token, task, recordText(records[i]))
		}
	}
}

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
		if records[i].State != wordRunning || incarnationOf(records[i]) != incarnations[token] {
			w.t.Fatalf("%s: %s%s is not running in its process %s: the daemon records it %s", name, token, on, incarnations[token], recordText(records[i]))
		}
	}
}

func (w *openStepWalk) incarnations() map[claim.Token]string {
	w.t.Helper()
	held := map[claim.Token]string{}
	for _, c := range w.records() {
		held[c.Token] = incarnationOf(c)
	}
	return held
}

func (w *openStepWalk) sessions() map[claim.Token]string {
	w.t.Helper()
	held := map[claim.Token]string{}
	for _, c := range w.records() {
		held[c.Token] = c.Session
	}
	return held
}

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

func (w *openStepWalk) watch(name, until string, done func() bool, check func()) {
	w.t.Helper()
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool {
		check()
		return done()
	}) {
		w.t.Fatalf("UNKNOWN %s: %s did not happen within 30s, so the check watched nothing that could act", name, until)
	}
	check()
}

func (w *openStepWalk) passesRun() (until string, done func() bool) {
	passes, sweeps := w.passes.count(), len(w.rt.CallsOf("ReconcileOrphans"))
	until = fmt.Sprintf("a whole pod pass and orphan sweep after pod pass %d and sweep %d", passes, sweeps)
	return until, func() bool {
		return w.passes.count() >= passes+2 && len(w.rt.CallsOf("ReconcileOrphans")) >= sweeps+2
	}
}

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
		case "Stop":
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

func (w *openStepWalk) launchesOf(mark int, token claim.Token) []string {
	var launched []string
	for _, call := range w.rt.Calls()[mark:] {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			launched = append(launched, fmt.Sprintf("%s generation %d", call.Method, call.Spec.Generation))
		}
	}
	return launched
}

func (w *openStepWalk) refusedStartOf(token claim.Token) bool {
	w.pod.mu.Lock()
	defer w.pod.mu.Unlock()
	return slices.ContainsFunc(w.pod.refusedStarts, func(start string) bool { return strings.HasPrefix(start, string(token)+" ") })
}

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

func (w *openStepWalk) openOwnTurn(c *stepClaimant) {
	w.t.Helper()
	c.send(shimwire.AgentStart{})
	c.waitState(supervise.StateWorking)
}

func (w *openStepWalk) closeOwnTurn(c *stepClaimant) {
	w.t.Helper()
	c.mu.Lock()
	sh := c.sh
	c.mu.Unlock()
	c.reportActivity(w.d, sh, claim.BackgroundWork{})
	c.send(shimwire.AgentEnd{})
	c.waitState(supervise.StateIdle)
}

func (w *openStepWalk) settle(name string) {
	w.t.Helper()
	until, done := w.passesRun()
	waiting := until
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		if w.passOverPrompts(name) || w.working() {
			until, done = w.passesRun()
			waiting = until + ", with no prompt and no turn of an agent the test does not hold between"
			return false
		}
		if !done() {
			waiting = until
			return false
		}
		if owed := w.deliveriesOwed(); len(owed) > 0 {
			waiting = "an empty outbox and no pending delivery of " + w.key + "; it still holds " + strings.Join(owed, "; ")
			return false
		}
		return !w.promptWaiting()
	}) {
		w.t.Fatalf("UNKNOWN %s: the agents of %s did not settle within %s: it waited for %s; the daemon records %v",
			name, w.key, stepRecordsWait, waiting, w.recordTexts())
	}
}

func (w *openStepWalk) deliveriesOwed() []string {
	w.t.Helper()
	rows, err := w.st.Pool().Query(w.t.Context(), `select id, kind, coalesce(payload->>'op', ''), attempts, next_at, last_error
		from outbox where issue = $1 order by id`, w.key)
	if err != nil {
		w.t.Fatalf("read the outbox rows of %s: %v", w.key, err)
	}
	var owed []string
	for rows.Next() {
		var (
			id                int64
			kind, op, lastErr string
			attempts          int
			nextAt            time.Time
		)
		if err := rows.Scan(&id, &kind, &op, &attempts, &nextAt, &lastErr); err != nil {
			rows.Close()
			w.t.Fatalf("read the outbox rows of %s: %v", w.key, err)
		}
		owed = append(owed, fmt.Sprintf("outbox row %d %s %s (attempts %d, next %s, last error %q)", id, kind, op, attempts, nextAt.Format(time.RFC3339), lastErr))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		w.t.Fatalf("read the outbox rows of %s: %v", w.key, err)
	}
	for _, c := range w.records() {
		if p := c.Pending; p != nil {
			owed = append(owed, fmt.Sprintf("pending delivery %s of %s (delivered %t, confirmed %t)", p.ID, c.Token, p.DeliveredAt != nil, p.ConfirmedAt != nil))
		}
	}
	return owed
}

func (w *openStepWalk) promptWaiting() bool {
	if len(w.queue) > 0 {
		return true
	}
	for _, c := range w.claims {
		if len(c.prompts) > 0 {
			return true
		}
	}
	return false
}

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

func (w *openStepWalk) working() bool {
	w.t.Helper()
	return w.anyClaimInTurn(func(token claim.Token) bool { return !w.held[token] })
}

func (w *openStepWalk) anyClaimInTurn(wants func(claim.Token) bool) bool {
	w.t.Helper()
	status, body := w.d.request(http.MethodGet, "/legion/v1/operator/claims", nil, true)
	if status != http.StatusOK {
		w.t.Fatalf("read the issue's live turns: %d %s", status, body)
	}
	var list struct {
		Claims []struct {
			Token  claim.Token
			Issue  string
			InTurn *bool `json:"inTurn"`
		} `json:"claims"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		w.t.Fatalf("decode the issue's live turns: %v", err)
	}
	var inspected, inTurn bool
	for _, c := range list.Claims {
		if c.Issue != w.key || !wants(c.Token) {
			continue
		}
		if c.InTurn == nil {
			w.t.Fatalf("UNKNOWN live turns: the operator route did not serve inTurn for %s", c.Token)
		}
		inspected, inTurn = true, inTurn || *c.InTurn
	}
	if !inspected {
		w.t.Fatalf("UNKNOWN live turns: the operator route served no matching claims of %s", w.key)
	}
	return inTurn
}

type openStepClock struct {
	t         *testing.T
	mu        sync.Mutex
	shift     time.Duration
	timers    map[*openStepTimer]bool
	holdAfter func() bool
	gate      chan struct{}
	held      int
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

// Sleep returns at once, as heldClock's and waveClock's do, so no wait of the daemon runs on the
// wall clock: a launch's backoff (supervise's backOff) and a session hold's release attempts.
// While the test holds sleeps, a sleep that begins once the test's condition holds waits instead
// for the test to let it go, or for ctx's end (holdSleepsAfter).
func (c *openStepClock) Sleep(ctx context.Context, _ time.Duration) error {
	c.mu.Lock()
	holdAfter, gate := c.holdAfter, c.gate
	c.mu.Unlock()
	if holdAfter == nil || !holdAfter() {
		return ctx.Err()
	}
	c.mu.Lock()
	c.held++
	c.mu.Unlock()
	select {
	case <-gate:
	case <-ctx.Done():
	}
	return ctx.Err()
}

func (c *openStepClock) holdSleepsAfter(after func() bool) (release func()) {
	gate := make(chan struct{})
	c.mu.Lock()
	c.holdAfter, c.gate = after, gate
	c.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			c.holdAfter, c.gate = nil, nil
			c.mu.Unlock()
			close(gate)
		})
	}
}

func (c *openStepClock) sleepsHeld() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held
}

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

type podPassCounter struct{ passes atomic.Int64 }

func (p *podPassCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.Contains(q.SQL, "i.phase = 'done' and i.status = any($2)") {
		p.passes.Add(1)
	}
	return ctx
}

func (*podPassCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (p *podPassCounter) count() int64 { return p.passes.Load() }
