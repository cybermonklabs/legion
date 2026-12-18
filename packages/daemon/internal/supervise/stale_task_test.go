<<<<<<< A
=======
package supervise

// A claim on an older plugin contract, in each state and at each event the machine decides: one
// row for each machine row of the state table of the lazy relaunch. At a new contract the daemon
// relaunches no idle claim at once. A task the daemon hands an idle stale claim relaunches it, and
// the task reaches the new process in the same prompt as the relaunch's record; a claim in a turn
// that began before this daemon started, or that carries a confirmed task, is relaunched at that
// turn's end; and a turn a message starts on an idle stale claim runs on the old plugin.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	// staleRelaunchLine is the line every stale-plugin relaunch writes as it is raised
	// (relaunchStale), with the trigger that raised it.
	staleRelaunchLine = "supervise: the process speaks another plugin contract; relaunching it onto the current plugin"
	// staleHoldLine is the line a relaunch held for the claim's turn writes (holdStaleRelaunch).
	staleHoldLine = "supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end"
	// staleDroppedLine is the line a stale-plugin relaunch's wake writes where its claim started a
	// turn while it waited (runWake, refreshOverturned).
	staleDroppedLine = "supervise: this stale-plugin relaunch is dropped, since its claim speaks this daemon's contract or is in a turn"
)

// stale makes the daemon of h speak the next plugin contract and serve from it, onto which it can
// relaunch, so the claim the walk brought up on the harness's own contract is below the floor. The
// harness's own registrations record the new contract (register), so a process a relaunch starts
// comes up current.
func stale(h *harness) {
	h.deps.PluginContract, h.m.deps.PluginContract = refreshContract, refreshContract
	h.deps.PluginFloor, h.m.deps.PluginFloor = refreshContract, refreshContract
	h.m.deps.PluginRelaunchable = true
}

// wantNoStaleRelaunch is a claim no stale-plugin relaunch was raised for, and whose process the
// runtime was asked to replace no more often than resumes times.
func (h *harness) wantNoStaleRelaunch(resumes int) {
	h.t.Helper()
	if lines := h.logs.lines(staleRelaunchLine); len(lines) != 0 {
		h.t.Fatalf("relaunch lines = %q, want none", lines)
	}
	h.wantCalls("Resume", resumes)
}

func TestAStaleClaimInEveryStateAndEvent(t *testing.T) {
	const next = "review the pull request"
	for _, row := range []struct {
		name  string
		drive func(t *testing.T)
	}{
		{
			// Idle or ready | the daemon hands it a task: one relaunch, of the launch kind, which
			// the line names as the task's; the task waits for the launch, and the new process's
			// first prompt is the relaunch's record and the task together.
			name: "idle, a task",
			drive: func(t *testing.T) {
				h := pacedHarness(t, wakeRate)
				h.reach(StateIdle)
				h.advance(time.Second)
				h.reportActivity()
				sent := len(h.prompts())
				stale(h)

				h.must(RequestDeliver{Claim: h.token, Task: next, ID: "outbox:42", Row: 42, Generation: 7})

				waiting := h.wantWaitingWake(WakeLaunch)
				h.wantPrompts(sent)
				if p := h.pending(); p.Task != next || !p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
					t.Fatalf("the task while its relaunch waits is %+v, want %q queued unread", p, next)
				}
				if lines := h.logs.lines(staleRelaunchLine); len(lines) != 1 || len(h.logs.lines(staleRelaunchLine, "trigger=task")) != 1 {
					t.Fatalf("relaunch lines = %q, want one, naming the task as its trigger", lines)
				}

				h.advance(waiting.At.Sub(h.clock.Now()))
				h.wantState(StateLaunching)
				h.wantCalls("Resume", 1)
				h.wantWakeLine(h.token, "kind=launch", "waited=true")
				h.relaunched()

				got := h.wantPrompts(sent + 1)[sent]
				if got.DeliveryID != "outbox:42" || !strings.HasSuffix(got.Message, "\n\n"+next) {
					t.Fatalf("the new process's first prompt is %+v, want the relaunch's record followed by task %q under outbox:42", got, next)
				}
				wantSays(t, got.Message,
					"Your previous process ended because it ran an older plugin and was started again on the current one.",
					saysNoTurn)
				wantSaysNot(t, got.Message, saysTurnCut, saysTaskTurn, saysNoReport, "stopped with that process")
				ended := h.claim().EndedWork
				if ended.Cause != endStalePlugin || !ended.Tells() {
					t.Fatalf("the relaunch recorded %+v, want an untold end of the stale plugin's process", ended)
				}
			},
		},
		{
			// Idle or ready | the daemon's own delivery of a relaunch's record (relaunchAfterDrop):
			// sent to the stale process as it is, with no relaunch raised.
			name: "ready, the daemon's own delivery of a relaunch's record",
			drive: func(t *testing.T) {
				h := newHarness(t)
				holds := true
				h.m.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return holds, nil }
				h.reach(StateReady)
				h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", Phase: phase.Implementing, Generation: 5})
				h.must(StreamTurnStart{Claim: h.token})
				h.reportActivity("subagent")
				h.observe(runtime.Gone)
				// The death's relaunch comes up current and ready with no connection, so its task
				// waits for the shim's hello; meanwhile the daemon moves to the next contract and the
				// issue leaves the task's phase.
				h.connect()
				h.register()
				h.conns.Remove(h.token)
				h.ready()
				sent := len(h.prompts())
				stale(h)
				holds = false

				h.connect()

				p := h.pending()
				ended := h.claim().EndedWork
				if !relaunchTask(p.ID) || !ended.Tells() {
					t.Fatalf("the claim holds %+v with record %+v, want the daemon's own delivery of an untold record", p, ended)
				}
				if got := h.wantPrompts(sent + 1)[sent]; got.DeliveryID != p.ID || got.Message != RelaunchSentence(ended) {
					t.Fatalf("the stale process was sent %+v, want the record's sentence alone under %s", got, p.ID)
				}
				h.wantNoStaleRelaunch(1)
			},
		},
		{
			// Idle or ready | a task sendPending drops: dropped, with no relaunch and no delivery
			// of a record.
			name: "idle, a task the send drops",
			drive: func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateIdle)
				sent := len(h.prompts())
				stale(h)
				h.m.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }

				h.must(RequestDeliver{Claim: h.token, Task: next, Phase: phase.Implementing, Generation: 5})

				if p := h.claim().Pending; p != nil {
					t.Fatalf("the claim holds %+v, want the task dropped and no delivery of a record", p)
				}
				if lines := h.logs.lines("the issue has left the phase, run or entry this task was queued for"); len(lines) != 1 {
					t.Fatalf("drop lines = %q, want one", lines)
				}
				h.wantPrompts(sent)
				h.wantNoStaleRelaunch(0)
				h.wantState(StateIdle)
			},
		},
		{
			// Idle or ready, its process's shim not connected | the daemon hands it a task: the
			// relaunch replaces that process, so the task raises it with no hello, as one
			// relaunch of the launch kind that the line names as the task's, and the new process's
			// first prompt is the relaunch's record and the task together.
			name: "idle with no connection, a task",
			drive: func(t *testing.T) {
				h := pacedHarness(t, wakeRate)
				h.reach(StateIdle)
				sent := len(h.prompts())
				stale(h)
				h.conns.Remove(h.token)

				h.must(RequestDeliver{Claim: h.token, Task: next, ID: "outbox:42", Row: 42, Generation: 7})

				waiting := h.wantWaitingWake(WakeLaunch)
				if lines := h.logs.lines(staleRelaunchLine); len(lines) != 1 || len(h.logs.lines(staleRelaunchLine, "trigger=task")) != 1 {
					t.Fatalf("relaunch lines = %q, want one, naming the task as its trigger", lines)
				}
				h.advance(waiting.At.Sub(h.clock.Now()))
				h.wantState(StateLaunching)
				h.wantCalls("Resume", 1)
				h.wantWakeLine(h.token, "kind=launch", "waited=true")
				h.relaunched()

				ended := h.claim().EndedWork
				if got, want := h.wantPrompts(sent + 1)[sent], relaunchSentence(ended, true)+"\n\n"+next; got.Message != want {
					t.Fatalf("the new process's first prompt is %+v, want %q", got, want)
				}
			},
		},
		{
			// Idle or ready, its process's shim not connected | a task the send's drop decision
			// drops: no relaunch, and the task waits for the hello, whose send drops it.
			name: "idle with no connection, a task the send drops",
			drive: func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateIdle)
				sent := len(h.prompts())
				stale(h)
				h.m.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }
				h.conns.Remove(h.token)

				h.must(RequestDeliver{Claim: h.token, Task: next, Phase: phase.Implementing, Generation: 5})

				if p := h.claim().Pending; p == nil || p.Task != next {
					t.Fatalf("the claim holds %+v, want the task waiting for the hello", p)
				}
				h.wantNoStaleRelaunch(0)
				h.wantState(StateIdle)

				h.connect()

				if p := h.claim().Pending; p != nil {
					t.Fatalf("the claim after the hello holds %+v, want the task dropped", p)
				}
				if lines := h.logs.lines("the issue has left the phase, run or entry this task was queued for"); len(lines) != 1 {
					t.Fatalf("drop lines = %q, want one", lines)
				}
				h.wantPrompts(sent)
				h.wantNoStaleRelaunch(0)
			},
		},
		{
			// Idle or ready, its process's shim not connected, a task held from before the boot |
			// the runtime cannot read the process: the reading raises the relaunch the task owes,
			// since that process may never say hello or read alive again.
			name: "idle with no connection and a task held from before the boot, an uncertain reading",
			drive: func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateIdle)
				sent := len(h.prompts())
				h.conns.Remove(h.token)
				h.must(RequestDeliver{Claim: h.token, Task: next, ID: "outbox:42", Row: 42, Generation: 7})
				h.wantNoStaleRelaunch(0)
				h.deps.PluginContract, h.deps.PluginFloor, h.deps.PluginRelaunchable = refreshContract, refreshContract, true
				h.restart()

				h.observe(runtime.Uncertain)

				if lines := h.logs.lines(staleRelaunchLine, "trigger=task"); len(lines) != 1 {
					t.Fatalf("relaunch lines = %q, want one, naming the task as its trigger", lines)
				}
				h.wantCalls("Resume", 1)
				h.relaunched()
				ended := h.claim().EndedWork
				if got, want := h.wantPrompts(sent + 1)[sent], relaunchSentence(ended, true)+"\n\n"+next; got.Message != want {
					t.Fatalf("the new process's first prompt is %+v, want %q", got, want)
				}
			},
		},
		{
			// Idle or ready, a reviewer whose head moved | a task: the relaunch at the record's
			// head decides first, and the task goes to the process it starts.
			name: "idle reviewer whose head moved, a task",
			drive: func(t *testing.T) {
				h, recorded := newReviewerHarness(t, "head-1")
				h.reach(StateIdle)
				sent := len(h.prompts())
				stale(h)
				recorded.set("head-2")
				h.specs.setReviewHead("head-2")

				h.must(RequestDeliver{Claim: h.token, Task: next, ID: "outbox:42", Row: 42, Generation: 7})

				h.wantState(StateLaunching)
				h.wantNoStaleRelaunch(1)
				if lines := h.logs.lines("supervise: the reviewer's process works at another head than its record's"); len(lines) != 1 {
					t.Fatalf("review head lines = %q, want one", lines)
				}
				h.relaunched()
				if got := h.wantPrompts(sent + 1)[sent]; got.DeliveryID != "outbox:42" {
					t.Fatalf("the reviewer's new process was sent %+v, want the task", got)
				}
			},
		},
		{
			// Idle or ready | a message starts a turn: the turn runs on the old plugin, a post
			// that reaches it holds nothing, and its end relaunches nothing.
			name: "idle, a message turn",
			drive: func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateIdle)
				stale(h)
				h.m.deps.Started = h.clock.Now()
				h.advance(time.Minute)

				h.mustQuiet(StreamTurnStart{Claim: h.token})
				h.wantState(StateWorking)
				h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
				if h.m.staleRelaunch != nil {
					t.Fatalf("a relaunch waits for the message turn (%q), want none: that turn began after the daemon started", *h.m.staleRelaunch)
				}
				h.mustQuiet(StreamTurnEnd{Claim: h.token})

				h.wantState(StateIdle)
				h.wantNoStaleRelaunch(0)
				if lines := h.logs.lines(staleHoldLine); len(lines) != 0 {
					t.Fatalf("hold lines = %q, want none", lines)
				}
			},
		},
		{
			// Working, in a task's turn | the pass: the relaunch is held for the turn's end, and
			// the turn runs on.
			name: "working on a confirmed task, the pass",
			drive: func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateWorking)
				stale(h)

				h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

				h.wantState(StateWorking)
				if h.m.staleRelaunch == nil || *h.m.staleRelaunch != "sweep" {
					t.Fatalf("the relaunch held for the turn is %v, want the sweep's", h.m.staleRelaunch)
				}
				if lines := h.logs.lines(staleHoldLine, "trigger=sweep"); len(lines) != 1 {
					t.Fatalf("hold lines = %q, want one", lines)
				}
				h.wantNoStaleRelaunch(0)
			},
		},
		{
			// Working, posted | the turn ends with no task pending: relaunched at that end, its
			// wake paced where a rate is set.
			name: "working, posted, the turn ends with no task pending",
			drive: func(t *testing.T) {
				h := pacedHarness(t, wakeRate)
				h.reach(StateWorking)
				sent := len(h.prompts())
				stale(h)
				h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

				h.must(StreamTurnEnd{Claim: h.token})
				h.reportActivity()

				if p := h.claim().Pending; p != nil {
					t.Fatalf("the claim holds %+v, want the turn's task retired", p)
				}
				waiting := h.wantWaitingWake(WakePluginRefresh)
				h.wantCalls("Resume", 0)
				h.advance(waiting.At.Sub(h.clock.Now()))
				h.wantState(StateLaunching)
				h.wantCalls("Resume", 1)
				h.wantWakeLine(h.token, "kind=plugin-refresh", "waited=true")
				if lines := h.logs.lines(staleRelaunchLine, "trigger=sweep"); len(lines) != 1 {
					t.Fatalf("relaunch lines = %q, want one, of the sweep that found the claim", lines)
				}
				h.relaunched()
				h.wantPrompts(sent)
				h.wantNoEnded()
			},
		},
		{
			// Working, posted | the turn ends with a task pending: relaunched at that end, and the
			// task goes to the new process after its ready. The turn is one a message started
			// before this daemon started, which the pass posts too.
			name: "working, posted, the turn ends with a task pending",
			drive: func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateIdle)
				sent := len(h.prompts())
				h.advance(time.Minute)
				h.mustQuiet(StreamTurnStart{Claim: h.token})
				h.advance(time.Minute)
				h.m.deps.Started = h.clock.Now()
				stale(h)
				h.must(StalePlugin{Claim: h.token, Trigger: "boot"})
				if h.m.staleRelaunch == nil {
					t.Fatal("no relaunch waits for the turn that began before the daemon started")
				}
				h.must(RequestDeliver{Claim: h.token, Task: next, ID: "outbox:42", Row: 42, Generation: 7})
				h.wantPrompts(sent)

				h.mustQuiet(StreamTurnEnd{Claim: h.token})

				h.wantState(StateLaunching)
				h.wantCalls("Resume", 1)
				if lines := h.logs.lines(staleRelaunchLine, "trigger=boot"); len(lines) != 1 {
					t.Fatalf("relaunch lines = %q, want one, of the boot that found the claim", lines)
				}
				h.relaunched()
				ended := h.claim().EndedWork
				if got, want := h.wantPrompts(sent + 1)[sent], relaunchSentence(ended, true)+"\n\n"+next; got.Message != want {
					t.Fatalf("the new process's first prompt is %+v, want %q", got, want)
				}
			},
		},
		{
			// A turn-end relaunch waits in the pacing | a message starts a turn before the
			// let-out: the let-out lets no process go, the turn runs on, the line says the claim
			// moves at its next task, and the turn's end, with no task pending, relaunches nothing.
			name: "a turn-end relaunch waits in the pacing, a turn starts",
			drive: func(t *testing.T) {
				h := pacedHarness(t, wakeRate)
				h.reach(StateWorking)
				stale(h)
				h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
				h.must(StreamTurnEnd{Claim: h.token})
				waiting := h.wantWaitingWake(WakePluginRefresh)
				kept := h.locator()

				h.mustQuiet(StreamTurnStart{Claim: h.token})
				h.advance(waiting.At.Sub(h.clock.Now()))

				h.wantState(StateWorking)
				h.wantCalls("Resume", 0)
				h.wantCalls("Suspend", 0)
				if got := h.claim().Locator; got == nil || *got != kept {
					t.Fatalf("the claim records %+v, want the process it is working on, %+v", got, kept)
				}
				if lines := h.logs.lines(staleDroppedLine, "kind=plugin-refresh"); len(lines) != 1 {
					t.Fatalf("drop lines = %q, want one, of the turn-end relaunch", lines)
				}
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
				h.wantState(StateIdle)
				if held := h.m.View().WakeWaiting; held != nil {
					t.Fatalf("the claim holds wake %+v, want none: no task is pending", held)
				}
				h.wantCalls("Resume", 0)
			},
		},
		{
			// A task's relaunch waits in the pacing | a message starts a turn before the let-out:
			// the let-out lets no process go, the turn runs on, the task stays pending, and the
			// turn's end raises the relaunch again.
			name: "a task's relaunch waits in the pacing, a turn starts",
			drive: func(t *testing.T) {
				h := pacedHarness(t, wakeRate)
				h.reach(StateIdle)
				sent := len(h.prompts())
				stale(h)
				h.must(RequestDeliver{Claim: h.token, Task: next, ID: "outbox:42", Row: 42, Generation: 7})
				waiting := h.wantWaitingWake(WakeLaunch)
				kept := h.locator()

				h.mustQuiet(StreamTurnStart{Claim: h.token})
				h.advance(waiting.At.Sub(h.clock.Now()))

				h.wantState(StateWorking)
				h.wantCalls("Resume", 0)
				if got := h.claim().Locator; got == nil || *got != kept {
					t.Fatalf("the claim records %+v, want the process it is working on, %+v", got, kept)
				}
				if lines := h.logs.lines(staleDroppedLine, "kind=launch"); len(lines) != 1 {
					t.Fatalf("drop lines = %q, want one, of the task's relaunch", lines)
				}
				if p := h.pending(); p.Task != next || !p.ConfirmedAt.IsZero() {
					t.Fatalf("the task after the dropped relaunch is %+v, want %q still pending", p, next)
				}

				h.mustQuiet(StreamTurnEnd{Claim: h.token})

				again := h.wantWaitingWake(WakeLaunch)
				if lines := h.logs.lines(staleRelaunchLine, "trigger=task"); len(lines) != 2 {
					t.Fatalf("relaunch lines = %q, want the task's two", lines)
				}
				h.advance(again.At.Sub(h.clock.Now()))
				h.wantCalls("Resume", 1)
				h.relaunched()
				ended := h.claim().EndedWork
				if got, want := h.wantPrompts(sent + 1)[sent], relaunchSentence(ended, true)+"\n\n"+next; got.Message != want {
					t.Fatalf("the new process's first prompt is %+v, want %q", got, want)
				}
			},
		},
		{
			// A post that crosses its turn's end: the claim was posted in a turn that began before
			// the daemon started, and the turn ended and a message turn began before the machine
			// took the post. The message turn holds no relaunch, and its end relaunches nothing.
			name: "a post that crosses its turn's end into a message turn",
			drive: func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateWorking)
				h.advance(time.Minute)
				h.m.deps.Started = h.clock.Now()
				stale(h)
				h.must(StreamTurnEnd{Claim: h.token})
				h.advance(time.Minute)
				h.mustQuiet(StreamTurnStart{Claim: h.token})

				h.must(StalePlugin{Claim: h.token, Trigger: "boot"})

				if h.m.staleRelaunch != nil {
					t.Fatalf("a relaunch waits for the message turn (%q), want none", *h.m.staleRelaunch)
				}
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
				h.wantState(StateIdle)
				h.wantNoStaleRelaunch(0)
			},
		},
		{
			// Suspended, failed, launching, queued | any: nothing; the claim's next launch starts a
			// process on this daemon's plugin by itself.
			name: "no process, any event",
			drive: func(t *testing.T) {
				for _, state := range []ClaimState{StateQueued, StateFailed, StateLaunching, StateQueued} {
					t.Run(string(state), func(t *testing.T) {
						h := newHarnessOf(t, fixture(state))
						h.m.deps.PluginRelaunchable = true
						before := h.claim()

						h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
						h.must(StaleTask{Claim: h.token, Generation: before.Generation})

						if after := h.claim(); after.State != before.State || after.Generation != before.Generation {
							t.Fatalf("the claim moved from %s at %d to %s at %d", before.State, before.Generation, after.State, after.Generation)
						}
						if calls := h.rt.Methods(); len(calls) > 0 {
							t.Fatalf("asked the runtime %v, want nothing", calls)
						}
					})
				}
			},
		},
		{
			// Any, where the daemon installs no plugin (a Claude Code role in a pod) | a task: sent
			// at once, since no relaunch can move that plugin.
			name: "no plugin install, a task",
			drive: func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateIdle)
				sent := len(h.prompts())
				stale(h)
				var read context.Context
				h.m.deps.NoPluginInstall = func(ctx context.Context, _ Claim) (bool, error) {
					read = ctx
					if _, bounded := ctx.Deadline(); !bounded {
						t.Error("the task's database-backed install read has no deadline")
					}
					return true, nil
				}

				h.must(RequestDeliver{Claim: h.token, Task: next, ID: "outbox:42", Row: 42, Generation: 7})
				if read == nil || read.Err() != context.Canceled {
					t.Fatalf("the task's install read kept its bound after returning: %v", read)
				}

				if got := h.wantPrompts(sent + 1)[sent]; got.Message != next {
					t.Fatalf("the prompt is %+v, want the task %q at once", got, next)
				}
				h.wantNoStaleRelaunch(0)
			},
		},
		{
			// Any, where the daemon cannot relaunch onto a plugin (degraded) | a task: sent at
			// once, since no relaunch is coming.
			name: "a daemon that cannot relaunch, a task",
			drive: func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateIdle)
				sent := len(h.prompts())
				stale(h)
				h.m.deps.PluginRelaunchable = false

				h.must(RequestDeliver{Claim: h.token, Task: next, ID: "outbox:42", Row: 42, Generation: 7})

				if got := h.wantPrompts(sent + 1)[sent]; got.Message != next {
					t.Fatalf("the prompt is %+v, want the task %q at once", got, next)
				}
				h.wantNoStaleRelaunch(0)
			},
		},
	} {
		t.Run(row.name, row.drive)
	}
}
>>>>>>> A-target
