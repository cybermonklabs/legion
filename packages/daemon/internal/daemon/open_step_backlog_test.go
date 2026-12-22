package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Check v-controller's backlog and todo points (amendments R36 and R42). A whole daemon under the
// Kubernetes runtime's fake, over a real Dispatch whose events reach it on its broker, runs the
// example plan to its two open steps, the first steps of tasks a and b, each on its own agent. A
// person then moves the issue to backlog in Dispatch: the stop leaves the issue in the workflow at
// its generation, no claim of it keeps a process, each keeps its session and stands queued, and
// its admission slot goes back. The person's todo returns that same run: Dispatch shows the issue
// in progress again at the generation the backlog found it at, it holds a slot, the daemon resumes
// the agent of each open step in its own session, and it launches no claim the backlog did not
// stop. At each point the test reads the issue's Dispatch status and the daemon's record of every
// claim of the issue (`legion claims list`).
//
// Its control, a patch of scripts/e2e/v-controller.sh: a person's backlog that leaves the workflow
// again, as before Agents B (v-controller-backlog-leave.patch), fails `backlog`.
func TestABacklogAndTodoKeepOneSessionOnEachOpenStep(t *testing.T) {
	t.Parallel()
	w := newOpenStepWalk(t, "v-controller-backlog-daemon.log")
	w.giveExamplePlan()
	w.openGate(phase.Implementing)
	starts := w.takeStarts("a", "b")
	for _, task := range []string{"a", "b"} {
		agent := starts[task].agent
		w.open[task] = agent.token
		agent.endTurn()
		agent.waitState(supervise.StateIdle)
	}
	w.settle("two open steps")
	w.point("two open steps", "in_progress", func() {
		if w.open["a"] == w.open["b"] {
			t.Fatalf("two open steps: the first steps of a and b went to one agent %s, want one agent on each", w.open["a"])
		}
		w.eachOpenStepHasItsAgent("two open steps", true)
	})

	var paused map[claim.Token]string
	var generation uint64
	w.point("backlog", "backlog", func() {
		paused = w.sessions()
		generation = readIssue(t, w.st.Pool(), w.key).Generation
		mark := len(w.rt.Calls())
		movedByPerson(t, w.dispatch.base, w.key, "backlog")
		var issue *record.Issue
		if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool {
			issue = readIssue(t, w.st.Pool(), w.key)
			return issue.DispatchStatus == "backlog" && issue.BacklogStopped && !w.anyProcess()
		}) {
			t.Fatalf("backlog: within %s of the person's move the daemon records Dispatch status %s, its backlog stop ended %t and the claims %v, want backlog, the stop ended and no process of %s",
				stepRecordsWait, issue.DispatchStatus, issue.BacklogStopped, w.recordTexts(), w.key)
		}
		if !record.InWorkflow(*issue) || issue.Generation != generation {
			t.Fatalf("backlog: once its stop ended %s stands at status %s, phase %s and generation %d, want it in the workflow at generation %d",
				w.key, issue.Status, issue.Phase, issue.Generation, generation)
		}
		// The stop writes its end and gives the slot back in one transaction (the outbox's
		// stopForBacklog).
		if slotHeld(t, w.st.Pool(), w.key) {
			t.Fatalf("backlog: %s still holds its admission slot once its stop ended", w.key)
		}
		until, done := w.passesRun()
		w.watch("backlog", until, done, func() {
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
			if c.State != "queued" {
				t.Fatalf("backlog: the daemon records %s, want queued with the session kept", recordText(c))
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
		if got := readIssue(t, w.st.Pool(), w.key).Generation; got != generation {
			t.Fatalf("todo: %s stands at generation %d, want %d, the generation it was paused at", w.key, got, generation)
		}
		if !slotHeld(t, w.st.Pool(), w.key) {
			t.Fatalf("todo: %s holds no admission slot once it is back", w.key)
		}
		w.eachOpenStepHasItsAgent("todo", true)
	})
}
