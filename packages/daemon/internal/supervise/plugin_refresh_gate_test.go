package supervise

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type refreshAsks struct {
	asked    int
	granted  int
	released int
}

type fakeAdmitter struct {
	mu          sync.Mutex
	refuse      bool
	asks        refreshAsks
	corrections []int
}

func newFakeAdmitter() *fakeAdmitter { return &fakeAdmitter{} }

var _ RefreshAdmitter = (*fakeAdmitter)(nil)

func (g *fakeAdmitter) Admit() *RefreshCredit {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asks.asked++
	if g.refuse {
		return nil
	}
	g.asks.granted++
	return &RefreshCredit{
		doRelease: func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.asks.released++
		},
	}
}

func (g *fakeAdmitter) Correct(waiting int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.corrections = append(g.corrections, waiting)
}

func (g *fakeAdmitter) refusing(refuse bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refuse = refuse
}

func (g *fakeAdmitter) counted() refreshAsks {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asks
}

func (g *fakeAdmitter) wantAsks(t *testing.T, why string, want refreshAsks) {
	t.Helper()
	if got := g.counted(); got != want {
		t.Fatalf("%s: the gate was asked %+v, want %+v", why, got, want)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.corrections) != 0 {
		t.Fatalf("%s: a machine corrected the gate with %v, want no correction: that is the sweep's own call", why, g.corrections)
	}
}

func gatedHarness(t *testing.T, rate int) (*harness, *fakeAdmitter) {
	t.Helper()
	gate := newFakeAdmitter()
	return pacedHarness(t, rate, func(d *Deps) { d.RefreshGate = gate }), gate
}

func (h *harness) refreshPass(gate *fakeAdmitter, trigger string) bool {
	h.t.Helper()
	credit := gate.Admit()
	if credit == nil {
		return false
	}
	h.must(StalePlugin{Claim: h.token, Trigger: trigger, Credit: credit})
	return true
}

func (h *harness) mustRefreshPass(gate *fakeAdmitter, trigger string) {
	h.t.Helper()
	if !h.refreshPass(gate, trigger) {
		h.t.Fatalf("the %s pass was refused its credit, want it granted", trigger)
	}
}

func TestARefreshAdmittedWhileIdleIsRelaunchedAtItsWakeAndGivesItsCreditBackThere(t *testing.T) {
	t.Parallel()
	h, gate := gatedHarness(t, wakeRate)
	h.reach(StateIdle)
	h.m.deps.PluginContract = refreshContract
	replaced := h.locator()

	h.reportActivity()
	h.mustRefreshPass(gate, "boot")

	waiting := h.wantWaitingWake(WakePluginRefresh)
	gate.wantAsks(t, "the refresh waiting its turn", refreshAsks{asked: 1, granted: 1})
	if got := h.claim(); got.State != StateIdle || got.Locator == nil || *got.Locator != replaced {
		t.Fatalf("the claim whose admitted refresh waits is %s recording %+v, want %s recording the process it still runs",
			got.State, got.Locator, StateIdle)
	}

	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantState(StateLaunching)
	h.wantStarts(h.token, 2)
	if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != replaced {
		t.Fatalf("the refresh's turn replaced %+v, want the process the gate left running, %+v", resume.Previous, replaced)
	}
	if got := h.claim(); got.PluginRelaunchFor != refreshContract {
		t.Fatalf("the claim after the refresh that ran is marked for %d, want %d", got.PluginRelaunchFor, refreshContract)
	}
	gate.wantAsks(t, "the refresh that ran its turn", refreshAsks{asked: 1, granted: 1, released: 1})
}

func TestARefreshWhoseClaimIsInATurnAtItsTurnRelaunchesNothingAndIsAdmittedAgainWhenIdle(t *testing.T) {
	t.Parallel()
	const next = "review the pull request"
	h, gate := gatedHarness(t, wakeRate)
	h.reach(StateIdle)
	h.m.deps.PluginContract = refreshContract
	kept := h.locator()

	h.reportActivity()
	h.mustRefreshPass(gate, "sweep")
	waiting := h.wantWaitingWake(WakePluginRefresh)

	h.must(RequestDeliver{Claim: h.token, Task: next, ID: "outbox:42", Row: 42, Generation: 7})
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)

	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantState(StateWorking)
	h.wantStarts(h.token, 1)
	h.wantCalls("Resume", 0)
	if got := h.claim(); got.Locator == nil || *got.Locator != kept {
		t.Fatalf("the claim whose refresh met its turn records %+v, want the process it is working on, %+v", got.Locator, kept)
	}
	if p := h.pending(); p.Task != next {
		t.Fatalf("the claim holds %+v, want the task %q it still has to work: the aborted wake takes nothing", p, next)
	}
	gate.wantAsks(t, "the refresh aborted at its turn", refreshAsks{asked: 1, granted: 1, released: 1})
	if lines := h.logs.lines("supervise: the fact this claim's plugin refresh was raised for is gone"); len(lines) != 1 {
		t.Fatalf("the aborted refresh logged %v, want one line saying why it relaunched nothing", lines)
	}

	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)

	h.mustRefreshPass(gate, "sweep")

	h.wantWaitingWake(WakePluginRefresh)
	gate.wantAsks(t, "the sweep after the turn ended", refreshAsks{asked: 2, granted: 2, released: 1})
}

func TestARefreshWhoseClaimRegisteredCurrentInsideTheWaitRelaunchesNothing(t *testing.T) {
	t.Parallel()
	h, gate := gatedHarness(t, wakeRate)
	h.reach(StateReady)
	h.m.deps.PluginContract = refreshContract
	kept := h.locator()

	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", Row: 7})
	acked := h.wantPrompts(1)[0].DeliveryID

	h.reportActivity()
	h.mustRefreshPass(gate, "sweep")
	waiting := h.wantWaitingWake(WakePluginRefresh)
	if _, awaiting := h.m.timers[TimerTurn]; awaiting {
		t.Fatal("the park left the turn bound of the process the refresh replaces armed, want it disarmed")
	}

	h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: refreshContract})

	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantStarts(h.token, 1)
	h.wantCalls("Resume", 0)
	if got := h.claim(); got.Locator == nil || *got.Locator != kept || got.PluginRelaunchFor != 0 {
		t.Fatalf("the claim whose refresh found it current records %+v marked for %d, want the process it still runs, %+v, marked for 0",
			got.Locator, got.PluginRelaunchFor, kept)
	}
	if p := h.pending(); p.ID != acked {
		t.Fatalf("the claim holds %+v, want the task %s it was already working", p, acked)
	}
	if _, awaiting := h.m.timers[TimerTurn]; !awaiting {
		t.Fatal("the acknowledged prompt the aborted refresh kept waits for its turn on nothing, want the bound armed again")
	}
	gate.wantAsks(t, "the refresh that found its claim current", refreshAsks{asked: 1, granted: 1, released: 1})
}

func TestEveryRefreshThatRaisesNoRelaunchGivesItsCreditBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		prepare func(h *harness, gate *fakeAdmitter)
		settle  func(h *harness)
		want    refreshAsks
	}{
		{"the contract is already this daemon's", func(h *harness, _ *fakeAdmitter) {
			h.reach(StateIdle)
		}, nil, refreshAsks{asked: 1, granted: 1, released: 1}},
		{"the lagged second admission, over a wake of this claim's that already waits", func(h *harness, gate *fakeAdmitter) {
			h.reach(StateIdle)
			h.m.deps.PluginContract = refreshContract
			h.reportActivity()
			h.mustRefreshPass(gate, "boot")
			h.wantWaitingWake(WakePluginRefresh)
		}, func(h *harness) {
			waiting := h.wantWaitingWake(WakePluginRefresh)
			h.advance(waiting.At.Sub(h.clock.Now()))
		}, refreshAsks{asked: 2, granted: 2, released: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, gate := gatedHarness(t, wakeRate)
			tc.prepare(h, gate)
			starts := h.starts(h.token)

			h.mustRefreshPass(gate, "sweep")

			if got := h.starts(h.token); got != starts {
				t.Fatalf("the runtime was asked to start the claim %d times, want the %d of before: this branch raises no relaunch", got, starts)
			}
			if tc.settle != nil {
				tc.settle(h)
			}
			waiting := 0
			if h.m.View().WakeWaiting != nil {
				waiting = 1
			}
			asks := gate.counted()
			if out := asks.granted - asks.released; out != waiting {
				t.Fatalf("the gate holds %d credits out over %d wake of this claim's waiting, want one credit for each: a credit is held for a waiting wake and nothing else",
					out, waiting)
			}
			gate.wantAsks(t, "the branch that raised no relaunch", tc.want)
		})
	}
}

func TestAnUncreditedRelaunchAsksTheGateAndRelaunchesNothingWhenItIsFull(t *testing.T) {
	t.Parallel()
	h, gate := gatedHarness(t, wakeRate)
	h.reach(StateIdle)
	h.m.deps.PluginContract = refreshContract
	starts := h.starts(h.token)

	h.reportActivity()
	gate.refusing(true)
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

	h.wantState(StateIdle)
	if got := h.starts(h.token); got != starts {
		t.Fatalf("the runtime was asked to start the claim %d times, want the %d of before: the gate refused this relaunch", got, starts)
	}
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the claim whose uncredited relaunch the gate refused names wake %+v, want none", held)
	}
	gate.wantAsks(t, "the uncredited relaunch the gate refused", refreshAsks{asked: 1})
	if lines := h.logs.lines("supervise: this claim's stale-plugin relaunch reached the refresh gate with no credit of its own and the gate is full"); len(lines) != 1 {
		t.Fatalf("the refused relaunch logged %v, want one line saying it waits for the next sweep", lines)
	}
}

func TestARefreshOverAClaimWithNoProcessToReplaceGivesItsCreditBack(t *testing.T) {
	t.Parallel()
	h, gate := gatedHarness(t, wakeRate)
	h.reach(StateSuspended)
	h.m.deps.PluginContract = refreshContract

	credit := gate.Admit()
	if credit == nil {
		t.Fatal("the gate refused the first admission of a fresh gate")
	}
	err := h.insideDecision(h.m, func() error { return h.m.refreshPlugin(h.ctx, "sweep", credit) })
	if err != nil {
		t.Fatalf("the refresh of a suspended claim = %v, want nil", err)
	}

	h.wantState(StateSuspended)
	h.wantCalls("Resume", 0)
	gate.wantAsks(t, "the refresh of a claim with no process to replace", refreshAsks{asked: 1, granted: 1, released: 1})
}

func TestTheRelaunchHeldForATurnAsksTheGateAtThatTurnsEnd(t *testing.T) {
	t.Parallel()
	h, gate := gatedHarness(t, wakeRate)
	h.reach(StateWorking)
	h.m.deps.PluginContract = refreshContract
	replaced := h.locator()

	h.mustRefreshPass(gate, "sweep")

	if h.m.staleRelaunch == nil {
		t.Fatal("no relaunch waits for the turn: the claim in a turn was decided where it stood")
	}
	gate.wantAsks(t, "the relaunch held for the turn", refreshAsks{asked: 1, granted: 1, released: 1})

	h.reportActivity()
	h.must(StreamTurnEnd{Claim: h.token})

	waiting := h.wantWaitingWake(WakePluginRefresh)
	gate.wantAsks(t, "the turn's end asking for the held relaunch", refreshAsks{asked: 2, granted: 2, released: 1})

	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantStarts(h.token, 2)
	if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != replaced {
		t.Fatalf("the relaunch the turn's end raised replaced %+v, want the process the turn ran on, %+v", resume.Previous, replaced)
	}
	gate.wantAsks(t, "the relaunch of the ended turn, run", refreshAsks{asked: 2, granted: 2, released: 2})
}

func TestAHeldRelaunchTheGateRefusesAtTheTurnsEndWaitsForTheNextSweep(t *testing.T) {
	t.Parallel()
	h, gate := gatedHarness(t, wakeRate)
	h.reach(StateWorking)
	h.m.deps.PluginContract = refreshContract

	h.mustRefreshPass(gate, "sweep")
	if h.m.staleRelaunch == nil {
		t.Fatal("no relaunch waits for the turn: the claim in a turn was decided where it stood")
	}

	gate.refusing(true)
	h.reportActivity()
	h.must(StreamTurnEnd{Claim: h.token})

	h.wantState(StateIdle)
	h.wantStarts(h.token, 1)
	h.wantCalls("Resume", 0)
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the claim whose relaunch the gate refused names wake %+v, want none", held)
	}
	if h.m.staleRelaunch != nil {
		t.Fatalf("the refused relaunch waits for a turn again (%q), want it left to the next sweep: this turn has ended", *h.m.staleRelaunch)
	}
	gate.wantAsks(t, "the turn's end the gate refused", refreshAsks{asked: 2, granted: 1, released: 1})
	if lines := h.logs.lines("supervise: this claim's stale-plugin relaunch reached the refresh gate with no credit of its own and the gate is full"); len(lines) != 1 {
		t.Fatalf("the refused relaunch logged %v, want one line saying it waits for the next sweep", lines)
	}

	gate.refusing(false)
	h.mustRefreshPass(gate, "sweep")

	waiting := h.wantWaitingWake(WakePluginRefresh)
	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantStarts(h.token, 2)
	gate.wantAsks(t, "the sweep after a credit came free", refreshAsks{asked: 3, granted: 2, released: 2})
}

func TestARefreshWhoseWakeIsLetGoWithTheClaimsProcessGivesItsCreditBack(t *testing.T) {
	t.Parallel()
	h, gate := gatedHarness(t, wakeRate)
	h.reach(StateIdle)
	h.m.deps.PluginContract = refreshContract

	h.reportActivity()
	h.mustRefreshPass(gate, "sweep")
	h.wantWaitingWake(WakePluginRefresh)

	h.must(RequestSuspend{Claim: h.token, Reason: "the operator drains the tree", By: SuspendedByOperator})

	h.wantState(StateSuspended)
	h.wantStarts(h.token, 1)
	h.wantCalls("Suspend", 1)
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the suspended claim names wake %+v, want none: the wake went with the process it was parked over", held)
	}
	gate.wantAsks(t, "the refresh whose wake was let go with the claim's process", refreshAsks{asked: 1, granted: 1, released: 1})
}

func TestARefreshWhoseTurnEndsAHeldSuspensionGivesItsCreditBack(t *testing.T) {
	t.Parallel()
	h, gate := gatedHarness(t, wakeRate)
	h.reach(StateIdle)
	h.m.deps.PluginContract = refreshContract

	h.reportActivity()
	h.mustRefreshPass(gate, "sweep")
	waiting := h.wantWaitingWake(WakePluginRefresh)

	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", ID: "outbox:42", Row: 42, Generation: 7})
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	if err := h.handle(RequestSuspend{Claim: h.token, Reason: "the operator drains the tree", By: SuspendedByOperator}); !suspensionHeld(err) {
		t.Fatalf("the suspend of a claim in a turn = %v, want the hold", err)
	}

	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantState(StateSuspended)
	h.wantStarts(h.token, 1)
	h.wantCalls("Resume", 0)
	h.wantCalls("Suspend", 1)
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the suspended claim names wake %+v, want none: its turn ended the suspension instead of launching", held)
	}
	gate.wantAsks(t, "the refresh whose turn ended the suspension held over its claim", refreshAsks{asked: 1, granted: 1, released: 1})
}

type cleanupReservedAfterFirstCheckStore struct {
	*memStore
	answered int
}

func (s *cleanupReservedAfterFirstCheckStore) CheckLaunch(ctx context.Context, c Claim) error {
	s.answered++
	if s.answered > 1 {
		return treelifecycle.ErrCleanupReserved
	}
	return s.memStore.CheckLaunch(ctx, c)
}

func TestARefreshTheLaunchPathRefusesGivesItsCreditBack(t *testing.T) {
	t.Parallel()
	h, gate := gatedHarness(t, wakeRate)
	h.reach(StateIdle)
	h.m.deps.PluginContract = refreshContract
	kept := h.locator()
	h.m.deps.Store = &cleanupReservedAfterFirstCheckStore{memStore: h.store}

	h.reportActivity()
	credit := gate.Admit()
	if credit == nil {
		t.Fatal("the sweep pass was refused its credit, want it granted")
	}
	err := h.handle(StalePlugin{Claim: h.token, Trigger: "sweep", Credit: credit})
	if !errors.Is(err, treelifecycle.ErrCleanupReserved) {
		t.Fatalf("the relaunch the launch path refused = %v, want the reservation's wait", err)
	}

	if got := h.claim(); got.State != StateIdle || got.Locator == nil || *got.Locator != kept {
		t.Fatalf("the claim whose relaunch the launch path refused is %s recording %+v, want %s recording the process it still runs",
			got.State, got.Locator, StateIdle)
	}
	h.wantStarts(h.token, 1)
	if got := h.claim(); got.PluginRelaunchFor != 0 {
		t.Fatalf("PluginRelaunchFor after the refusal = %d, want 0: only a launch that starts a process writes the mark", got.PluginRelaunchFor)
	}
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the claim whose relaunch the launch path refused names wake %+v, want none", held)
	}
	gate.wantAsks(t, "the refresh the launch path refused", refreshAsks{asked: 1, granted: 1, released: 1})
}

func (h *harness) taskTheAgentTook() string {
	h.t.Helper()
	h.must(RequestDeliver{Claim: h.token, Task: "review the pull request", ID: "outbox:42", Row: 42, Generation: 7})
	p := h.pending()
	if p.DeliveredAt.IsZero() {
		h.t.Fatalf("the task is %+v, want it prompted and acknowledged: a task the daemon held back is settled by the turn that ends", p)
	}
	return p.ID
}

func (h *harness) turnEndsWithItsResultToCome(sent string) {
	h.t.Helper()
	h.must(StreamTurnStart{Claim: h.token, DeliveryID: sent})
	h.wantState(StateWorking)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	if p := h.pending(); p.ID != sent || p.ConfirmedAt.IsZero() {
		h.t.Fatalf("the task after the turn ended is %+v, want %s still confirmed: the prompt's result decides whose turn that was", p, sent)
	}
}

func (h *harness) wantTakeBackRefused(gate *fakeAdmitter, kept runtime.Locator, why string) {
	h.t.Helper()
	h.wantState(StateIdle)
	h.wantStarts(h.token, 1)
	h.wantCalls("Resume", 0)
	if got := h.claim(); got.Locator == nil || *got.Locator != kept {
		h.t.Fatalf("%s: the claim records %+v, want the process it still runs, %+v", why, got.Locator, kept)
	}
	if p := h.pending(); p.ConfirmedAt.IsZero() {
		h.t.Fatalf("%s: the claim holds %+v, want the task still confirmed: the take-back's write did not land", why, p)
	}
	if held := h.m.View().WakeWaiting; held != nil {
		h.t.Fatalf("%s: the claim names wake %+v, want none", why, held)
	}
	gate.wantAsks(h.t, why, refreshAsks{asked: 1, granted: 1, released: 1})

	h.store.fail("PutDelivery", nil)
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

	h.wantWaitingWake(WakePluginRefresh)
	gate.wantAsks(h.t, "the uncredited post after "+why, refreshAsks{asked: 2, granted: 2, released: 1})
}

func TestATakeBackTheStoreRefusesAtTheRefreshsTurnGivesTheCreditBack(t *testing.T) {
	t.Parallel()
	h, gate := gatedHarness(t, wakeRate)
	h.reach(StateIdle)
	kept := h.locator()
	sent := h.taskTheAgentTook()

	h.m.deps.PluginContract = refreshContract
	h.reportActivity()
	h.mustRefreshPass(gate, "sweep")
	waiting := h.wantWaitingWake(WakePluginRefresh)
	h.turnEndsWithItsResultToCome(sent)

	h.store.fail("PutDelivery", errBoom)
	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantTakeBackRefused(gate, kept, "the take-back the store refused at the refresh's turn")
}

func TestATakeBackTheStoreRefusesAtTheRelaunchsOwnDecisionGivesTheCreditBack(t *testing.T) {
	t.Parallel()
	h, gate := gatedHarness(t, wakeRate)
	h.reach(StateIdle)
	kept := h.locator()
	sent := h.taskTheAgentTook()
	h.turnEndsWithItsResultToCome(sent)
	h.m.deps.PluginContract = refreshContract

	h.reportActivity()
	h.store.fail("PutDelivery", errBoom)
	credit2 := gate.Admit()
	if credit2 == nil {
		t.Fatal("the sweep pass was refused its credit, want it granted")
	}
	if err := h.handle(StalePlugin{Claim: h.token, Trigger: "sweep", Credit: credit2}); !errors.Is(err, errBoom) {
		t.Fatalf("the relaunch whose take-back the store refused = %v, want the store's refusal", err)
	}

	if got := h.claim(); got.PluginRelaunchFor != 0 {
		t.Fatalf("PluginRelaunchFor after the refused take-back = %d, want 0: only a launch that starts a process writes the mark", got.PluginRelaunchFor)
	}
	h.wantTakeBackRefused(gate, kept, "the take-back the store refused at the relaunch's own decision")
}
