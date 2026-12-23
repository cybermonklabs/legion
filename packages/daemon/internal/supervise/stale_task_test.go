package supervise

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	staleRelaunchLine       = "supervise: the process speaks another plugin contract; relaunching it onto the current plugin"
	staleHoldLine           = "supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end"
	staleDroppedLine        = "supervise: this plugin refresh is dropped"
	owedWorkUnavailableLine = "supervise: the ready process cannot take the work it owes; the work stays owed"
)

func stale(h *harness) {
	h.deps.PluginContract, h.m.deps.PluginContract = refreshContract, refreshContract
	h.m.deps.PluginRelaunchable = true
}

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
			name: "idle, a task",
			drive: func(t *testing.T) {
				h := pacedHarness(t, wakeRate)
				h.reach(StateIdle)
				h.advance(time.Second)
				h.reportActivity()
				sent := len(h.prompts())
				stale(h)

				h.must(RequestDeliver{Claim: h.token, Task: next, MinPluginContract: refreshContract, ID: "outbox:42", Row: 42, Generation: 7})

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
			name: "idle, a task the send drops",
			drive: func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateIdle)
				sent := len(h.prompts())
				stale(h)
				h.m.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }

				h.must(RequestDeliver{Claim: h.token, Task: next, MinPluginContract: refreshContract, Phase: phase.Implementing, Generation: 5})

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
			name: "idle with no connection, a task",
			drive: func(t *testing.T) {
				h := pacedHarness(t, wakeRate)
				h.reach(StateIdle)
				sent := len(h.prompts())
				stale(h)
				h.conns.Remove(h.token)

				h.must(RequestDeliver{Claim: h.token, Task: next, MinPluginContract: refreshContract, ID: "outbox:42", Row: 42, Generation: 7})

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
			name: "idle with no connection, a task the send drops",
			drive: func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateIdle)
				sent := len(h.prompts())
				stale(h)
				h.m.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }
				h.conns.Remove(h.token)

				h.must(RequestDeliver{Claim: h.token, Task: next, MinPluginContract: refreshContract, Phase: phase.Implementing, Generation: 5})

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
			name: "idle with no connection and a task held from before the boot, an uncertain reading",
			drive: func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateIdle)
				sent := len(h.prompts())
				h.conns.Remove(h.token)
				if err := h.insideDecision(h.m, func() error {
					return h.m.queue(h.ctx, RequestDeliver{Claim: h.token, Task: next, MinPluginContract: refreshContract, ID: "outbox:42", Row: 42, Generation: 7})
				}); err != nil {
					t.Fatal(err)
				}
				h.wantNoStaleRelaunch(0)
				h.deps.PluginContract, h.deps.PluginRelaunchable = refreshContract, true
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
			name: "idle reviewer whose head moved, a task",
			drive: func(t *testing.T) {
				h, recorded := newReviewerHarness(t, "head-1")
				h.reach(StateIdle)
				sent := len(h.prompts())
				stale(h)
				recorded.set("head-2")
				h.specs.setReviewHead("head-2")

				h.must(RequestDeliver{Claim: h.token, Task: next, MinPluginContract: refreshContract, ID: "outbox:42", Row: 42, Generation: 7})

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
			name: "idle, a message turn",
			drive: func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateIdle)
				stale(h)
				h.advance(time.Minute)

				h.mustQuiet(StreamTurnStart{Claim: h.token})
				h.wantState(StateWorking)
				h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
				if h.m.staleRelaunch != nil {
					t.Fatalf("a relaunch waits for the message turn (%q), want none: the claim holds no task", *h.m.staleRelaunch)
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
			name: "working on a confirmed task, the pass",
			drive: func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateWorking)
				stale(h)

				h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

				h.wantState(StateWorking)
				if h.m.staleRelaunch != nil || len(h.logs.lines(staleHoldLine)) != 0 {
					t.Fatalf("the sweep held a relaunch for work already taken: %v", h.m.staleRelaunch)
				}
				h.wantNoStaleRelaunch(0)
			},
		},
		{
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
				h.wantNoStaleRelaunch(0)
				if waiting := h.m.View().WakeWaiting; waiting != nil {
					t.Fatalf("the finished task left a refresh wake %+v", waiting)
				}
				h.wantState(StateIdle)
				h.wantPrompts(sent)
				h.wantNoEnded()
			},
		},
		{
			name: "working, posted, the turn ends with a task pending",
			drive: func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateIdle)
				sent := len(h.prompts())
				h.advance(time.Minute)
				h.mustQuiet(StreamTurnStart{Claim: h.token})
				h.advance(time.Minute)
				stale(h)
				h.must(RequestDeliver{Claim: h.token, Task: next, MinPluginContract: refreshContract, ID: "outbox:42", Row: 42, Generation: 7})
				h.must(StalePlugin{Claim: h.token, Trigger: "boot"})
				if h.m.staleRelaunch == nil {
					t.Fatal("no relaunch waits for the task queued behind the turn")
				}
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
			name: "a turn-end relaunch waits in the pacing, a turn starts",
			drive: func(t *testing.T) {
				h, waiting := refreshParked(t)
				h.m.deps.PluginRelaunchable = true
				kept := h.locator()

				h.mustQuiet(StreamTurnStart{Claim: h.token})
				h.advance(waiting.At.Sub(h.clock.Now()))

				h.wantState(StateWorking)
				h.wantCalls("Resume", 0)
				h.wantCalls("Stop", 0)
				if got := h.claim().Locator; got == nil || *got != kept {
					t.Fatalf("the claim records %+v, want the process it is working on, %+v", got, kept)
				}
				if lines := h.logs.lines(staleDroppedLine, "kind=plugin-refresh"); len(lines) != 1 {
					t.Fatalf("drop lines = %q, want one, of the turn-end relaunch", lines)
				}
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
				h.wantState(StateIdle)
				h.wantCalls("Resume", 0)
				nextWake := h.wantWaitingWake(WakeLaunch)
				h.advance(nextWake.At.Sub(h.clock.Now()))
				h.wantCalls("Resume", 1)
			},
		},
		{
			name: "a task's relaunch waits in the pacing, a turn starts",
			drive: func(t *testing.T) {
				h := pacedHarness(t, wakeRate)
				h.reach(StateIdle)
				sent := len(h.prompts())
				stale(h)
				h.must(RequestDeliver{Claim: h.token, Task: next, MinPluginContract: refreshContract, ID: "outbox:42", Row: 42, Generation: 7})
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
			name: "a post that crosses its turn's end into a message turn",
			drive: func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateWorking)
				h.advance(time.Minute)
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
			name: "no process, any event",
			drive: func(t *testing.T) {
				for _, state := range []ClaimState{StateFailed, StateLaunching, StateQueued} {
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
			name: "no plugin install, a marked task",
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

				err := h.handle(RequestDeliver{Claim: h.token, Task: next, MinPluginContract: refreshContract, ID: "outbox:42", Row: 42, Generation: 7})
				var blocked *PluginContractUnavailable
				if !errors.As(err, &blocked) || blocked.Required != refreshContract || blocked.Delivery != "outbox:42" {
					t.Fatalf("the marked task's refusal = %+v (%v), want required floor %d naming delivery outbox:42", blocked, err, refreshContract)
				}
				if read == nil || read.Err() != context.Canceled {
					t.Fatalf("the task's install read kept its bound after returning: %v", read)
				}

				h.wantPrompts(sent)
				if p := h.pending(); p.Task != next || !p.ConfirmedAt.IsZero() {
					t.Fatalf("the refused task is %+v, want it still owed", p)
				}
				h.wantNoStaleRelaunch(0)
			},
		},
		{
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
