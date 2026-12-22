// The walk of the whole-daemon v-controller proofs (amendment R42) over the tasks rig
// (tasks_rig_test.go): the claim of each task's open step, the daemon's pod passes it counts, and
// the points each proof prints and fails by (point), which scripts/e2e/v-controller.sh reads.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// wordRunning is the operator route's word of a claim whose session runs.
const wordRunning = string(api.ClaimRunning)

// openStepWalk is a v-controller proof's walk over the tasks rig: the pod passes it counts (none
// where the proof runs no pod pass), and the claim of each task's open step.
type openStepWalk struct {
	*tasksRig
	passes *podPassCounter
	open   map[string]claim.Token
}

// newOpenStepWalk boots the tasks rig with Dispatch's events on the daemon's broker, over a
// runtime the pod pass runs over. The pod pass is fast and the sweep runs each second, so a wait
// for passes is seconds long. The silence bound is production's: it is the kept path that sends a
// quiet worker its task again. The daemon's whole log is kept as the Job's artifact named artifact
// (keepDaemonLog).
func newOpenStepWalk(t *testing.T, artifact string) *openStepWalk {
	t.Helper()
	w := &openStepWalk{passes: &podPassCounter{}, open: map[string]claim.Token{}}
	logs := &syncBuffer{}
	keepDaemonLog(t, artifact, logs)
	w.tasksRig = newTasksRigWith(t, tasksRigOptions{dispatchEvents: true, podPass: true, silence: 30 * time.Minute, logs: logs,
		tune: func(o *overrides) {
			o.idleTick = 200 * time.Millisecond
			o.orphanSweep = time.Second
			o.storeTracer = w.passes
		}})
	if !testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool { return w.passes.count() > 0 }) {
		t.Fatal("UNKNOWN pod pass: no pod pass ran within 30s of the boot, so a check of what a pass does cannot see one")
	}
	return w
}

// keepDaemonLog writes logs, the daemon's JSON log, as the artifact name of the build Job the test
// runs in (LEGION_GO_JOB_ARTIFACTS) once the test and every cleanup registered after this one have
// run, its daemon's stop among them. It is the evidence scripts/e2e/v-controller.sh reads that a
// control's mutated code ran; diagnose prints only its end. Outside such a Job it keeps nothing.
func keepDaemonLog(t *testing.T, name string, logs *syncBuffer) {
	t.Helper()
	t.Cleanup(func() {
		dir := os.Getenv("LEGION_GO_JOB_ARTIFACTS")
		if dir == "" {
			return
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(logs.String()), 0o644); err != nil {
			t.Errorf("keep the daemon's log %s: %v", name, err)
		}
	})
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
			switch api.ClaimWord(c.State) {
			case api.ClaimQueued, api.ClaimStarting, api.ClaimRunning, api.ClaimFailedToStart:
			default:
				w.t.Fatalf("%s: the daemon records %s, which has no claim lifecycle word", name, recordText(c))
			}
		}
	})
}

// recordText is one claim's record as a point prints it.
func recordText(c api.OperatorClaim) string {
	return fmt.Sprintf("%s %s (process %s, session %s, lastStartFailure %q)",
		c.Token, c.State, incarnationOf(c), c.Session, c.LastStartFailure)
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
		if run && (records[i].State != wordRunning || records[i].Locator == nil) {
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
		if records[i].State != wordRunning || records[i].Locator == nil {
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
		if records[i].State != wordRunning || incarnationOf(records[i]) != incarnations[token] {
			w.t.Fatalf("%s: %s%s is not running in its process %s: the daemon records it %s", name, token, on, incarnations[token], recordText(records[i]))
		}
	}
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

// watch runs check until done answers true, at each poll and once after: what a point must not see
// can land after the read that would otherwise end it, so the point watches until the work that
// could make it has run, counted by done rather than timed. check fails the point itself. A done
// that never answers true within 30s is no clean window, and fails the point as unknown; until
// names what done waits for, for that failure.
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

// passesRun is a done for watch: one whole pod pass and one whole orphan sweep that both began
// after this call, which are what act on a quiet claim. Each loop runs one pass or sweep at a
// time, so the second start after the call ends the first one that began after it.
func (w *openStepWalk) passesRun() (until string, done func() bool) {
	passes, sweeps := w.passes.count(), len(w.rt.CallsOf("ReconcileOrphans"))
	until = fmt.Sprintf("a whole pod pass and orphan sweep after pod pass %d and sweep %d", passes, sweeps)
	return until, func() bool {
		return w.passes.count() >= passes+2 && len(w.rt.CallsOf("ReconcileOrphans")) >= sweeps+2
	}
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

// settle is the walk's barrier before a point reads what the daemon did. It passes over every
// prompt an agent of the issue holds, and returns once, with no prompt passed over and no claim of
// the issue in a turn since, the work that could send a prompt has run: a whole pod pass and a
// whole orphan sweep that both began after the last prompt (passesRun; the sweep is where the
// daemon tells the workflow of a worker nothing will prompt, which sends a quiet worker its task
// again past the silence bound, tellSilentPhaseWorkers), and then the outbox holds no row of the
// issue and no claim of the issue holds a pending delivery, so nothing the daemon queued is still
// on its way to an agent (deliveriesOwed). A prompt or a turn met meanwhile starts the barrier
// again from the passes, and so does a prompt waiting for the walk at its end (promptWaiting). An
// agent in a turn makes a quiet check meaningless. A prompt that tells a step of a task must tell
// that agent's own open step (passOverOne). Nothing here is timed: a barrier that does not complete
// within stepRecordsWait proves nothing settled, and fails as unknown, naming what it still waited
// for.
func (w *openStepWalk) settle(name string) {
	w.t.Helper()
	until, done := w.passesRun()
	waiting := until
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		if w.passOverPrompts(name) || w.working() {
			until, done = w.passesRun()
			waiting = until + ", with no prompt and no turn of an agent between"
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

// deliveriesOwed is each row of the issue the daemon's outbox holds and each pending delivery a
// claim of the issue holds, as a line of what it is: what the daemon has queued and not yet
// finished, which may still send an agent a prompt.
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

// promptWaiting says whether a prompt waits for the walk: one it held back (queue), or one an
// agent of the issue has received and the walk has not passed over.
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

// working says whether a claim of the issue is in a turn, as the operator route serves it
// (anyClaimInTurn).
func (w *openStepWalk) working() bool {
	w.t.Helper()
	return w.anyClaimInTurn(func(claim.Token) bool { return true })
}

// anyClaimInTurn says whether a claim of the issue that wants holds of is in a turn, as the
// operator route serves it. It decodes the route's wire field: an older daemon without the field
// must fail the check, not count as a daemon with no agent in a turn.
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
