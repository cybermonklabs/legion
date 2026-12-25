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
	restored.PluginContract = h.deps.PluginContract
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
		t.Fatalf("published after the return = %+v, want the return's own task", sent)
	}
}

func TestAHeldTaskEndsTheHoldItTookThoughATakeBackTookItBack(t *testing.T) {
	t.Parallel()
	restored := fixture(StateReady)
	restored.Pending.Phase, restored.Pending.Generation, restored.Pending.Entry = phase.Implementing, restored.Generation, 3
	h := newHarnessOf(t, restored)
	restored.PluginContract = h.deps.PluginContract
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

func TestTheDeliveryHoldEndsOnlyWhenTheOwedRetirementCommits(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "test the change", Phase: phase.Testing,
		Generation: 1, Entry: 4, PhaseAssignment: true, PhaseAssignmentEntry: 4})
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	type observed struct {
		source     string
		pending    bool
		completion PhaseCompletion
	}
	var wakes []observed
	h.m.mu.Lock()
	h.m.deps.DeliveryHoldEnds = func(_ Claim, source string) {
		_, pending := h.store.delivery(h.token)
		wakes = append(wakes, observed{source: source, pending: pending, completion: h.store.load(h.token).CompletedPhase})
	}
	h.m.mu.Unlock()
	h.store.fail("RetireDelivery", errBoom)
	if err := h.handle(StreamTurnEnd{Claim: h.token}); !errors.Is(err, errBoom) {
		t.Fatalf("the first retirement returned %v, want the forced write failure", err)
	}
	if _, pending := h.store.delivery(h.token); !pending || len(wakes) != 0 {
		t.Fatalf("after the refused retirement, pending=%t, wakes=%+v; want the stored task and no wake", pending, wakes)
	}
	h.store.fail("RetireDelivery", nil)
	h.observe(runtime.Alive)
	if len(wakes) != 1 || wakes[0].source != PendingTaskHold || wakes[0].pending ||
		wakes[0].completion.Phase != phase.Testing || wakes[0].completion.Entry != 4 {
		t.Fatalf("after the owed retirement, wakes=%+v; want one wake seeing the completed phase and no pending task", wakes)
	}
}

type retirementWithLostReply struct{ Store }

func (s retirementWithLostReply) RetireDelivery(ctx context.Context, c Claim, delivery string) error {
	if err := s.Store.RetireDelivery(ctx, c, delivery); err != nil {
		return err
	}
	return errBoom
}

func TestTheDeliveryHoldEndsOnceWhenARetirementReplyIsLost(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "test the change", Phase: phase.Testing,
		Generation: 1, Entry: 4, PhaseAssignment: true, PhaseAssignmentEntry: 4})
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	var wakes []string
	h.m.mu.Lock()
	h.m.deps.Store = retirementWithLostReply{h.m.deps.Store}
	h.m.deps.DeliveryHoldEnds = func(_ Claim, source string) {
		wakes = append(wakes, source)
		_, pending := h.store.delivery(h.token)
		completion := h.store.load(h.token).CompletedPhase
		if pending || completion.Phase != phase.Testing || completion.Entry != 4 {
			t.Errorf("hold ended before retirement committed: pending=%t, completion=%+v", pending, completion)
		}
	}
	h.m.mu.Unlock()
	if err := h.handle(StreamTurnEnd{Claim: h.token}); !errors.Is(err, errBoom) {
		t.Fatalf("retirement reply = %v, want the forced reply error after commit", err)
	}
	if _, pending := h.store.delivery(h.token); pending || len(wakes) != 0 {
		t.Fatalf("after the lost reply, pending=%t, wakes=%q; want a committed retirement and no wake until it is known", pending, wakes)
	}
	h.observe(runtime.Alive)
	h.observe(runtime.Alive)
	if !slices.Equal(wakes, []string{PendingTaskHold}) {
		t.Fatalf("after the repair found the committed row, hold wakes = %q, want one from the pending task", wakes)
	}
}

// The retirement of a stopped phase's task holds to the rules a standing publication, a turn that
// took the task and a relaunch's record keep, in each state those rules leave the task in. A task
// whose publish is still leaving waits for the send (ErrTaskSending) and goes once it has settled.
// A task published and not yet taken goes, so the return's own start
// is published at once rather than held behind the retired publication, and a card of the retired
// task the agent takes later takes nothing: the return's task waits for its own card, and the end
// of the turn that read the retired card publishes nothing again. A task a turn has taken goes,
// and that turn runs on as no task's turn and its end publishes nothing. A task a death took back
// from its turn goes, and the record of that death, which the task would have carried in front of
// itself, is published alone, as at every drop of sendPending's; the return's own start then
// reaches the worker with nothing in front of it.
func TestRetiringAStoppedPhasesTaskHoldsToTheStandingTakenAndRelaunchRules(t *testing.T) {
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

	t.Run("a task on its way waits for its send", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		gate := h.tasks.holdPublishes()
		if err := h.m.Handle(h.ctx, stopped); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the publish", gate.entered)
		if retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, run, stoppedEntry); retired || !errors.Is(err, ErrTaskSending) {
			t.Fatalf("a retirement while the publish is leaving = %t, %v; want ErrTaskSending", retired, err)
		}
		if p := h.pending(); p.ID != stopped.ID {
			t.Fatalf("pending while the publish is leaving = %+v, want the stopped phase's task kept", p)
		}
		gate.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

		retire(h)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the stopped phase's task is still pending as %+v", p)
		}
	})

	t.Run("a published task no card has taken", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(stopped)
		h.wantPrompts(1)
		retiredEvent := h.tasks.eventOf(stopped.ID)

		retire(h)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the stopped phase's task is still pending as %+v", p)
		}

		h.must(returned)
		if sent := h.wantPrompts(2)[1]; sent.Message != returned.Task || sent.DeliveryID != h.pending().ID {
			t.Fatalf("published after the retirement = %+v, want the return's task under its pending id", sent)
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamCardTaken{Claim: testToken, EventID: retiredEvent})
		if p := h.pending(); p.Task != returned.Task || !p.ConfirmedAt.IsZero() {
			t.Fatalf("pending after the retired task's card = %+v, want the return's task waiting untaken", p)
		}
		h.must(StreamTurnEnd{Claim: testToken})
		h.wantPrompts(2)
		if p := h.pending(); p.Task != returned.Task || !p.ConfirmedAt.IsZero() {
			t.Fatalf("pending after the retired card's turn = %+v, want the return's task waiting for its own card", p)
		}
	})

	t.Run("a task a turn has taken", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(stopped)
		h.wantPrompts(1)
		h.must(StreamTurnStart{Claim: testToken})
		h.take()
		h.wantState(StateWorking)

		retire(h)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the stopped phase's task is still pending as %+v", p)
		}
		h.wantState(StateWorking)
		h.must(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)
		h.wantPrompts(1)
	})

	t.Run("a relaunch's record that still tells", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(stopped)
		h.must(StreamTurnStart{Claim: testToken})
		h.take()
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
			t.Fatalf("the relaunched claim was published %+v, want the record's sentence alone under %s", sent, p.ID)
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.take()
		h.wantEndedTold(true, p.ID, "once the agent took the sentence's card")
		h.must(StreamTurnEnd{Claim: testToken})

		h.must(returned)
		if sent := h.wantPrompts(3)[2]; sent.Message != returned.Task {
			t.Fatalf("published after the return = %+v, want the return's task alone", sent)
		}
	})
}

func waitingParentClaim(role claim.Role) Claim {
	c := queuedClaim()
	c.Token, c.Role = claim.Token("legion-legion-legion-209-"+string(role)), role
	return c
}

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

func TestTheEndOfAProcessRetiresAClaimItsIssuesWaitStopped(t *testing.T) {
	t.Parallel()
	ends := []struct {
		name    string
		paced   bool
		decided func(t *testing.T, h *harness)
		end     func(h *harness)
	}{
		{name: "a death", end: func(h *harness) { h.observe(runtime.Gone) }},
		{name: "an end from outside the pod", end: func(h *harness) { h.observePodEnd(runtime.Gone, runtime.PodEndNotOurs) }},
		{name: "a displacement", end: func(h *harness) { h.observeDisplaced(runtime.Gone) }},
		{name: "the boot's replay of a death decided before the wait", paced: true,
			decided: func(t *testing.T, h *harness) {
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
			name          string
			role          claim.Role
			waiting       bool
			working, left bool
			retired       bool
			work          phase.Phase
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

				waits.Store(false)
				stands.Store(true)
				h.must(RequestRetry{Claim: h.token, Start: StartWork{Phase: tc.work, Generation: 1}})
				if end.paced && h.m.View().WakeWaiting != nil {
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

				h.must(RequestStop{Claim: h.token, By: SuspendedByOperator, Asked: true})
				if stored := h.store.load(h.token); stored.State != StateRetired || stored.RetireNoStop {
					t.Fatalf("the stored claim after the stop of its relaunch is %s with retireNoStop %v, want it retired and false: that stop is a stop",
						stored.State, stored.RetireNoStop)
				}
			})
		}
	}
}
