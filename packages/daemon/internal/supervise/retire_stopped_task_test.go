package supervise

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestRetiringAStoppedPhasesTaskLeavesNothingOfItToSend(t *testing.T) {
	t.Parallel()
	restored := fixture(StateReady)
	restored.Pending.Phase, restored.Pending.Generation, restored.Pending.Entry = phase.Implementing, restored.Generation, 3
	h := newHarnessOf(t, restored)
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return true, nil }
	h.start(restored)

	for _, other := range []struct {
		name       string
		phase      phase.Phase
		generation uint64
		entry      int64
	}{
		{name: "another phase", phase: phase.Reviewing, generation: restored.Generation, entry: 3},
		{name: "another run", phase: phase.Implementing, generation: restored.Generation + 1, entry: 3},
		{name: "a later entry than the stop names", phase: phase.Implementing, generation: restored.Generation, entry: 2},
	} {
		retired, err := h.m.RetireStoppedTask(h.ctx, other.phase, other.generation, other.entry)
		if err != nil || retired || h.m.Claim().Pending == nil {
			t.Fatalf("a retirement of %s = %t, %v, pending %+v; want the task left where it is", other.name, retired, err, h.m.Claim().Pending)
		}
	}

	retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, restored.Generation, 3)
	if err != nil || !retired {
		t.Fatalf("the retirement of the stopped phase's task = %t, %v; want it retired", retired, err)
	}
	if p := h.m.Claim().Pending; p != nil {
		t.Fatalf("the stopped phase's task is still pending as %+v", p)
	}

	h.conns.Register(testToken, h.conn)
	h.must(RequestReady{Claim: testToken, Generation: restored.Generation, Session: session})
	h.wantPrompts(0)

	h.must(RequestDeliver{Claim: testToken, Task: "carry the implementation on after the wait", ID: "outbox:9",
		Phase: phase.Implementing, Generation: restored.Generation, Entry: 4})
	if sent := h.wantPrompts(1)[0]; !strings.Contains(sent.Message, "carry the implementation on after the wait") {
		t.Fatalf("prompt after the return = %+v, want the return's own task", sent)
	}
}

func TestAHeldTaskEndsTheHoldItTookThoughATakeBackTookItBack(t *testing.T) {
	t.Parallel()
	restored := fixture(StateReady)
	restored.Pending.Phase, restored.Pending.Generation, restored.Pending.Entry = phase.Implementing, restored.Generation, 3
	h := newHarnessOf(t, restored)
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return true, nil }
	var held, ended []string
	h.deps.DeliveryWaits = func(_ Claim, _ bool, source string) error {
		held = append(held, source)
		return wait.Errorf("the pod lacks the recorded review commits")
	}
	h.deps.DeliveryHoldEnds = func(_ Claim, source string) { ended = append(ended, source) }
	h.start(restored)
	h.conns.Register(testToken, h.conn)
	h.must(RequestReady{Claim: testToken, Generation: restored.Generation, Session: session})
	h.wantPrompts(0)
	if len(held) == 0 {
		t.Fatal("the ready claim's task was never asked whether it waits for its pod")
	}

	before := h.m.Claim().Pending.ID
	h.m.mu.Lock()
	err := h.m.takeBackPending(h.ctx, taskRead)
	h.m.mu.Unlock()
	if after := h.m.Claim().Pending.ID; err != nil || after != before {
		t.Fatalf("the take-back = %v and left the task as %s, want it under its own id %s", err, after, before)
	}
	retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, restored.Generation, 3)
	if err != nil || !retired {
		t.Fatalf("the retirement of the held task = %t, %v; want it retired", retired, err)
	}
	if len(ended) != 1 || !slices.Contains(held, ended[0]) {
		t.Fatalf("the retirement ended the holds %q, want one, of a source the task was held under (%q)", ended, held)
	}
}

func TestRetiringAStoppedPhasesTaskHoldsToTheBusyLateAndRelaunchRules(t *testing.T) {
	t.Parallel()
	const run, stoppedEntry = 5, 3
	stopped := RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:3",
		Phase: phase.Implementing, Generation: run, Entry: stoppedEntry}
	returned := RequestDeliver{Claim: testToken, Task: "carry the implementation on after the wait", ID: "outbox:9",
		Phase: phase.Implementing, Generation: run, Entry: stoppedEntry + 1}
	retire := func(h *harness) {
		h.t.Helper()
		retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, run, stoppedEntry)
		if err != nil || !retired {
			h.t.Fatalf("the retirement of the stopped phase's task = %t, %v; want it retired", retired, err)
		}
	}
	turnBound := func(h *harness) bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		_, armed := h.m.timers[TimerTurn]
		return armed
	}

	t.Run("a task on its way waits for its send", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		gated := newGatedConn()
		h.conns.Register(testToken, gated)
		if err := h.m.Handle(h.ctx, stopped); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the send", gated.entered)
		if retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, run, stoppedEntry); retired || !errors.Is(err, ErrTaskSending) {
			t.Fatalf("a retirement while the prompt is leaving = %t, %v; want ErrTaskSending", retired, err)
		}
		if p := h.pending(); p.ID != stopped.ID {
			t.Fatalf("pending while the prompt is leaving = %+v, want the stopped phase's task kept", p)
		}
		gated.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

		retire(h)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the stopped phase's task is still pending as %+v", p)
		}
		if turnBound(h) {
			t.Fatal("the wait for the retired prompt's turn is still armed")
		}
	})

	t.Run("an acknowledged prompt whose turn has not started", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(stopped)
		late := h.wantPrompts(1)[0].DeliveryID
		if !turnBound(h) {
			t.Fatal("the acknowledged prompt waits for its turn on nothing, want the bound armed")
		}

		retire(h)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the stopped phase's task is still pending as %+v", p)
		}
		if turnBound(h) {
			t.Fatal("the wait for the retired prompt's turn is still armed, which holds every later send")
		}
		if outstanding := h.outstanding(); len(outstanding) != 0 {
			t.Fatalf("prompts still waiting on a result after the retirement = %v, want none", outstanding)
		}

		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.must(returned)
		h.wantPrompts(2)
		h.wantState(StateWorking)
		h.must(StreamTurnStart{Claim: testToken})
		if p := h.pending(); p.Task != returned.Task || !p.ConfirmedAt.IsZero() {
			t.Fatalf("pending in the retired prompt's turn = %+v, want the return's task waiting unconfirmed", p)
		}
		h.conn.FailPrompt(nil)
		h.conn.SetStreaming(false)
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: late, AgentInvoked: true})
		if sent := h.wantPrompts(3)[2]; sent.Message != returned.Task || sent.DeliveryID != h.pending().ID {
			t.Fatalf("sent after the retired prompt's turn = %+v, want the return's task under its pending id", sent)
		}
		if p := h.pending(); p.Task != returned.Task || !p.ConfirmedAt.IsZero() {
			t.Fatalf("pending after the retired prompt's result = %+v, want the return's task waiting for its own turn", p)
		}
	})

	t.Run("a task a busy answer holds", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.must(stopped)
		h.wantPrompts(1)
		h.wantState(StateWorking)

		retire(h)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the stopped phase's task is still pending as %+v", p)
		}
		h.wantState(StateWorking)
		h.must(StreamTurnStart{Claim: testToken})
		h.conn.FailPrompt(nil)
		h.conn.SetStreaming(false)
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)
		h.wantPrompts(1)
	})

	t.Run("a relaunch's record that still tells", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(stopped)
		h.must(StreamTurnStart{Claim: testToken})
		h.reportActivity("subagent")
		h.observe(runtime.Gone)
		if p := h.pending(); !p.Interrupted || p.Phase != phase.Implementing {
			t.Fatalf("the relaunching claim holds %+v, want the stopped phase's task its death took back", p)
		}
		h.wantState(StateLaunching)
		h.connect()
		h.register()
		h.conns.Remove(testToken)
		h.ready()
		h.wantPrompts(1)
		ended := h.claim().EndedWork
		if !ended.Tells() || !ended.TaskTurn {
			t.Fatalf("the death recorded %+v, want an untold record of the task's turn", ended)
		}

		retire(h)
		p := h.pending()
		if !relaunchTask(p.ID) || p.Task != RelaunchSentence(ended) || p.Phase != "" {
			t.Fatalf("after the retirement the claim holds %+v, want the daemon's own delivery of the record", p)
		}
		if retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, run, stoppedEntry); err != nil || retired {
			t.Fatalf("the row's retry = %t, %v; want the record's delivery, which names no phase, left where it is", retired, err)
		}

		h.connect()
		if sent := h.wantPrompts(2)[1]; sent.DeliveryID != p.ID || sent.Message != RelaunchSentence(ended) {
			t.Fatalf("the relaunched claim was sent %+v, want the record's sentence alone under %s", sent, p.ID)
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.wantEndedTold(true, p.ID, "once the sentence's turn began")
		h.must(StreamTurnEnd{Claim: testToken})

		h.must(returned)
		if sent := h.wantPrompts(3)[2]; sent.Message != returned.Task {
			t.Fatalf("prompt after the return = %+v, want the return's task alone", sent)
		}
	})
}

// waitingParentClaim is the queued claim of role on the issue the harness's claims are of.
func waitingParentClaim(role claim.Role) Claim {
	c := queuedClaim()
	c.Token, c.Role = claim.Token("legion-legion-legion-209-"+string(role)), role
	return c
}

// childrenWaitHarness is a harness over c whose machine reads the wait from waits and whether a
// task's step stands from stands, both set before the machine is built, as the daemon sets them. A
// paced harness puts its launches in the wake pacing (pacedDeps), where the relaunch a death raises
// can wait.
func childrenWaitHarness(t *testing.T, c Claim, waits, stands *atomic.Bool, paced bool) *harness {
	t.Helper()
	h := newBareHarness(t)
	if paced {
		h.pace = pacedDeps(wakeRate)
		h.pace(&h.deps)
	}
	h.deps.WaitsOnChildren = func(context.Context, Claim) (bool, error) { return waits.Load(), nil }
	h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return stands.Load(), nil }
	h.token = c.Token
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

// A claim the wait stopped is retired charged nothing, its session kept, at each recovery of an
// ended process, and its write is marked no stop (Claim.RetireNoStop). An operator's stop of the
// retired claim asks the store to stamp the stop's mark and releases nothing (stopRetired). The
// next start of its role (RequestRetry, as the outbox's start of a retired claim makes it)
// launches it again in that session, and a stop after that start is a stop again.
//
// The negative controls are retiresWhileChildrenWait answering false, which fails every retired
// row; died asking retireWhileChildrenWait after chargeDeath, which fails the death row of the
// turn on work its issue left; and runWake asking it of a death's relaunch alone, which fails the
// retired rows of the parked end from outside the pod and the parked displacement.
func TestTheEndOfAProcessRetiresAClaimItsIssuesWaitStopped(t *testing.T) {
	t.Parallel()
	ends := []struct {
		name  string
		paced bool
		// decided is what comes before the end the row judges, with the issue not yet waiting.
		decided func(t *testing.T, h *harness)
		end     func(h *harness)
	}{
		{name: "a death", end: func(h *harness) { h.observe(runtime.Gone) }},
		{name: "an end from outside the pod", end: func(h *harness) { h.observePodEnd(runtime.Gone, runtime.PodEndNotOurs) }},
		{name: "a displacement", end: func(h *harness) { h.observeDisplaced(runtime.Gone) }},
		{name: "the boot's replay of a death decided before the wait", paced: true,
			decided: func(t *testing.T, h *harness) {
				// Another claim's wake waits ahead, so the death's relaunch waits in the pacing and
				// the restart loses it, leaving the death decided in the store for the replay.
				queueAhead(h, 1)
				h.observe(runtime.Gone)
				h.wantWaitingWake(WakeLaunch)
				h.restart()
				if c := h.claim(); !c.DeathCharged || c.Locator == nil {
					t.Fatalf("the restored claim reads deathCharged %v over the process %+v, want the death decided over its process", c.DeathCharged, c.Locator)
				}
			},
			end: func(h *harness) { h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation}) }},
		{name: "the wake's turn of a death's relaunch parked before the wait", paced: true,
			decided: func(t *testing.T, h *harness) {
				queueAhead(h, 1)
				h.observe(runtime.Gone)
				h.wantWaitingWake(WakeLaunch)
			},
			end: func(h *harness) { h.advanceToTurn(h.m) }},
		{name: "the wake's turn of an end from outside the pod parked before the wait", paced: true,
			decided: func(t *testing.T, h *harness) {
				queueAhead(h, 1)
				h.observePodEnd(runtime.Gone, runtime.PodEndNotOurs)
				if h.m.View().WakeWaiting == nil {
					t.Fatal("the end from outside the pod parked no relaunch behind the wake ahead of it")
				}
			},
			end: func(h *harness) { h.advanceToTurn(h.m) }},
		{name: "the wake's turn of a displacement parked before the wait", paced: true,
			decided: func(t *testing.T, h *harness) {
				queueAhead(h, 1)
				h.observeDisplaced(runtime.Gone)
				if h.m.View().WakeWaiting == nil {
					t.Fatal("the displacement parked no replacement behind the wake ahead of it")
				}
			},
			end: func(h *harness) { h.advanceToTurn(h.m) }},
	}
	for _, end := range ends {
		for _, tc := range []struct {
			name    string
			role    claim.Role
			waiting bool
			// working is a turn on a task when the end comes, whose work the issue no longer holds
			// where left says so.
			working, left bool
			// retired is the end retiring the claim; work is the phase the next start is of.
			retired bool
			work    phase.Phase
		}{
			{name: "a waiting issue's architect", role: claim.RoleArchitect, waiting: true},
			{name: "a waiting issue's implementer", role: claim.RoleImplementer, waiting: true, retired: true, work: phase.Implementing},
			{name: "a waiting issue's planner", role: claim.RolePlanner, waiting: true, retired: true, work: phase.Planning},
			{name: "the architect of an issue that does not wait", role: claim.RoleArchitect},
			{name: "the implementer of an issue that does not wait", role: claim.RoleImplementer},
			{name: "the planner of an issue that does not wait", role: claim.RolePlanner},
			{name: "a waiting issue's implementer in a turn on work its issue left", role: claim.RoleImplementer,
				waiting: true, working: true, left: true, retired: true, work: phase.Implementing},
			{name: "the control: a waiting issue's implementer in a turn on work its issue still holds", role: claim.RoleImplementer,
				waiting: true, working: true},
		} {
			t.Run(end.name+"/"+tc.name, func(t *testing.T) {
				var waits, stands atomic.Bool
				stands.Store(true)
				h := childrenWaitHarness(t, waitingParentClaim(tc.role), &waits, &stands, end.paced)
				if tc.working {
					h.reach(StateReady)
					h.must(RequestDeliver{Claim: h.token, Task: "carry the implementation on", ID: "outbox:7", Row: 7,
						Phase: phase.Implementing, Generation: 1})
					h.must(StreamTurnStart{Claim: h.token})
					h.wantState(StateWorking)
				} else {
					h.reach(StateIdle)
				}
				if end.decided != nil {
					end.decided(t, h)
				}
				waits.Store(tc.waiting)
				stands.Store(!tc.left)
				starts, budgets := h.starts(h.token), h.budgets()

				end.end(h)

				if !tc.retired {
					h.wantStarts(h.token, starts+1)
					h.wantState(StateLaunching)
					return
				}
				h.wantStarts(h.token, starts)
				c := h.claim()
				if c.State != StateRetired || c.Session != session || c.Locator != nil {
					t.Fatalf("the claim after the end is %s over the session %q, recording the process %+v; want it retired, its session %q kept and no process recorded",
						c.State, c.Session, c.Locator, session)
				}
				if c.Budgets != budgets || c.DeathCharged {
					t.Fatalf("the claim's budgets after the end are %+v and deathCharged %v, want %+v and false: the retirement charges and decides nothing",
						c.Budgets, c.DeathCharged, budgets)
				}
				if stored := h.store.load(h.token); stored.State != StateRetired || stored.Session != session || stored.Budgets != budgets || stored.DeathCharged || !stored.RetireNoStop {
					t.Fatalf("the stored claim is %s over the session %q with budgets %+v, deathCharged %v and retireNoStop %v, want it retired over %q with %+v, false and true",
						stored.State, stored.Session, stored.Budgets, stored.DeathCharged, stored.RetireNoStop, session, budgets)
				}
				if w := h.m.View().WakeWaiting; w != nil {
					t.Fatalf("the machine's waiting wake after the end is %+v, want none: nothing relaunches the retired claim", w)
				}

				// An operator's stop of the retired claim stamps the stop's mark and nothing else.
				releases := len(h.calls("Release"))
				h.must(RequestStop{Claim: h.token, By: SuspendedByOperator, Asked: true})
				h.store.mu.Lock()
				stamped := slices.Clone(h.store.stamped)
				h.store.mu.Unlock()
				if !slices.Equal(stamped, []claim.Token{h.token}) || h.claim().State != StateRetired || len(h.calls("Release")) != releases {
					t.Fatalf("after the operator's stop the store stamped %v, the claim is %s and the runtime was asked for %d releases; want %s stamped, it retired, and the %d releases before",
						stamped, h.claim().State, len(h.calls("Release")), h.token, releases)
				}
				h.wantStarts(h.token, starts)

				// The next start of its role, at a step that stands, brings the claim back in its kept
				// session.
				waits.Store(false)
				stands.Store(true)
				h.must(RequestRetry{Claim: h.token, Start: StartWork{Phase: tc.work, Generation: 1}})
				if end.paced && h.m.View().WakeWaiting != nil {
					// The pacing can hold the start's launch behind the turn it gave the end.
					h.advanceToTurn(h.m)
				}
				h.wantStarts(h.token, starts+1)
				var resumes []fake.Call
				for _, call := range h.calls("Resume") {
					if call.Spec.Claim == h.token {
						resumes = append(resumes, call)
					}
				}
				if len(resumes) != 1 || resumes[0].Spec.ResumeSessionFile != sessionFile {
					t.Fatalf("the claim's Resume calls after the next start are %+v, want one resuming its kept session file %q", resumes, sessionFile)
				}

				// The claim left the wait's retirement, so a stop now is a stop.
				h.must(RequestStop{Claim: h.token, By: SuspendedByOperator, Asked: true})
				if stored := h.store.load(h.token); stored.State != StateRetired || stored.RetireNoStop {
					t.Fatalf("the stored claim after the stop of its relaunch is %s with retireNoStop %v, want it retired and false: that stop is a stop",
						stored.State, stored.RetireNoStop)
				}
			})
		}
	}
}
