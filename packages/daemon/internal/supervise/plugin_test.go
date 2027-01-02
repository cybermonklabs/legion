package supervise

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestAStalePluginRelaunchesTheClaimChargingNothing(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateRegistered, StateReady, StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			stale := h.locator()
			h.m.deps.PluginContract = 25
			h.rt.RefuseRunningPrevious = true

			if err := h.handle(StalePlugin{Claim: h.token}); err != nil {
				t.Fatalf("StalePlugin while %s = %v, want nil", state, err)
			}

			h.wantState(StateLaunching)
			h.wantBudgets(Budgets{})
			if claim := h.claim(); claim.PluginRelaunchFor != 25 {
				t.Fatalf("PluginRelaunchFor after the relaunch = %d, want 25", claim.PluginRelaunchFor)
			}
			resume := h.wantCalls("Resume", 1)[0]
			if resume.Previous == nil || *resume.Previous != stale || resume.Spec.ResumeSessionFile != sessionFile || resume.Spec.Generation != 2 {
				t.Fatalf("resumed %+v from %+v, want the recorded session after the stale incarnation, at generation 2", resume.Spec, resume.Previous)
			}
			if suspend := h.wantCalls("Stop", 1)[0]; suspend.Locator != stale {
				t.Fatalf("suspended %+v, want the stale process %+v", suspend.Locator, stale)
			}
			if methods := h.rt.Methods(); slices.Index(methods, "Stop") > slices.Index(methods, "Resume") {
				t.Fatalf("the runtime saw %v, want the stale process suspended before the resume", methods)
			}
		})
	}
}

func TestAStalePluginAlreadyCurrentDoesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	if err := h.handle(StalePlugin{Claim: h.token}); err != nil {
		t.Fatalf("StalePlugin while current = %v, want nil", err)
	}

	h.wantState(StateReady)
	h.wantBudgets(Budgets{})
	h.wantCalls("Resume", 0)
	h.wantCalls("Spawn", 1)
}

func TestAStaleControllerPluginKeepsItsTurnAndItsProcess(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := controllerClaim()
	h.token = c.Token
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "Legion controller start"})
	h.must(StreamTurnStart{Claim: h.token})
	sent := h.wantPrompts(1)[0].DeliveryID
	spawned := len(h.calls("Spawn"))
	h.m.deps.PluginContract = 25

	if err := h.handle(StalePlugin{Claim: h.token}); err != nil {
		t.Fatalf("StalePlugin mid-turn = %v, want nil", err)
	}
	h.wantState(StateWorking)
	if p := h.pending(); p.Interrupted || p.ID != sent || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the stale plugin = %+v, want the task %s still taken by its turn", p, sent)
	}

	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	h.wantBudgets(Budgets{})
	h.wantCalls("Spawn", spawned)
	h.wantCalls("Resume", 0)
}

// oweNextTask queues a task while the turn runs, so the claim owes work its process has not taken.
func (h *harness) oweNextTask() {
	h.t.Helper()
	h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		h.t.Fatalf("pending after the next task = %+v, want it owed and untaken", p)
	}
}

type refusableCheckLaunchStore struct {
	*memStore
	refuse bool
}

func (s *refusableCheckLaunchStore) CheckLaunch(ctx context.Context, c Claim) error {
	if s.refuse {
		return treelifecycle.ErrCleanupReserved
	}
	return s.memStore.CheckLaunch(ctx, c)
}

func TestATaskProcessResumesItsSessionOnlyAfterTheLaunchGateClears(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	before := h.claim()
	h.must(RequestEnd{Claim: h.token})
	h.wantState(StateQueued)
	guard := &refusableCheckLaunchStore{memStore: h.store, refuse: true}
	h.m.deps.Store = guard
	const binding = "stopped-answer-task-binding"
	if err := h.m.StartTaskProcess(h.ctx, binding, nil); !errors.Is(err, treelifecycle.ErrCleanupReserved) {
		t.Fatalf("task resume while the launch gate refused = %v, want the launch gate's refusal", err)
	}
	h.wantCalls("Resume", 0)
	h.wantState(StateQueued)
	guard.refuse = false
	if err := h.m.StartTaskProcess(h.ctx, binding, nil); err != nil {
		t.Fatal(err)
	}
	resume := h.wantCalls("Resume", 1)[0]
	if resume.Spec.ResumeSessionFile != before.SessionFile || h.claim().Generation <= before.Generation {
		t.Fatalf("task resume = %+v, want the saved session file %q after generation %d", resume.Spec, before.SessionFile, before.Generation)
	}
}

func TestAStalePluginRefusedByTheLaunchPathChangesNothing(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := fixture(StateWorking)
	c.PluginContract = 1
	c.Pending.Ran = true
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutDelivery(h.ctx, c.Token, *c.Pending); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	store := &refusableCheckLaunchStore{memStore: h.store, refuse: true}
	h.m.deps.Store = store
	h.m.deps.PluginContract = 24

	if err := h.handle(StalePlugin{Claim: h.token, Trigger: "boot"}); err != nil {
		t.Fatalf("StalePlugin while the turn runs = %v, want nil: the relaunch waits for the turn", err)
	}
	h.wantState(StateWorking)
	if p := h.pending(); p.Interrupted || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending while the turn runs = %+v, want the confirmed delivery untouched", p)
	}
	h.wantCalls("Resume", 0)
	h.oweNextTask()

	if err := h.handle(StreamTurnEnd{Claim: h.token}); !errors.Is(err, treelifecycle.ErrCleanupReserved) {
		t.Fatalf("the held relaunch refused by the launch path = %v, want the reservation's wait", err)
	}
	h.wantState(StateIdle)
	if claim := h.claim(); claim.PluginRelaunchFor != 0 {
		t.Fatalf("PluginRelaunchFor after the refusal = %d, want 0", claim.PluginRelaunchFor)
	}
	h.wantCalls("Resume", 0)
	if lines := h.logs.lines("relaunching it onto the current plugin"); len(lines) != 0 {
		t.Fatalf("logged %v, want no relaunching line while the refusal lasts", lines)
	}

	store.refuse = false
	if err := h.handle(StalePlugin{Claim: h.token, Trigger: "sweep"}); err != nil {
		t.Fatalf("StalePlugin once the refusal clears = %v, want nil", err)
	}
	h.wantState(StateLaunching)
	if claim := h.claim(); claim.PluginRelaunchFor != 24 || claim.Generation != 4 {
		t.Fatalf("claim after the sweep relaunch = %+v, want PluginRelaunchFor 24 at generation 4", claim)
	}
	h.wantCalls("Resume", 1)
	if lines := h.logs.lines("relaunching it onto the current plugin"); len(lines) != 1 {
		t.Fatalf("logged %v, want exactly one relaunching line once the refusal clears", lines)
	}
}

func TestAStalePluginIsIgnoredWhileLaunchingOrGone(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{
		StateQueued, StateLaunching, StateLaunching, StateShimConnected,
		StateQueued, StateFailed, StateQueued,
	} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarnessOf(t, fixture(state))
			h.m.deps.PluginContract = 24
			before := h.claim()

			if err := h.handle(StalePlugin{Claim: h.token}); err != nil {
				t.Fatalf("StalePlugin while %s = %v, want nil (ignored)", state, err)
			}

			after := h.claim()
			if after.State != before.State || after.Budgets != before.Budgets {
				t.Fatalf("claim moved: %+v -> %+v", before, after)
			}
			if calls := h.rt.Methods(); len(calls) > 0 {
				t.Fatalf("asked the runtime %v", calls)
			}
		})
	}
}

func TestAStaleRegistrationRelaunchesOnceUnchargedThenChargesUntilExhausted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.m.deps.PluginContract = 24
	h.m.deps.PluginRelaunchable = true
	h.m.deps.Limits.LaunchFailures = 2
	h.rt.RefuseRunningPrevious = true

	register := func() error {
		return h.handle(RequestRegister{
			Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
			CapabilityHash: []byte("capability"), PluginContract: 1,
		})
	}
	wantStale := func(err error) {
		t.Helper()
		var refusal claim.Refusal
		if !errors.As(err, &refusal) || refusal != claim.StalePluginContract(1, 24) {
			t.Fatalf("register = %v, want the stale-plugin refusal naming 1 and 24", err)
		}
	}

	wantStale(register())
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	if claim := h.claim(); claim.PluginRelaunchFor != 24 {
		t.Fatalf("PluginRelaunchFor after the first stale registration = %d, want 24", claim.PluginRelaunchFor)
	}

	wantStale(register())
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 1})

	wantStale(register())
	h.wantState(StateExhausted)
}

func TestAStaleRegistrationsRelaunchStopsTheProcessOnlyOnceTheRefusalIsWritten(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.m.deps.PluginContract = 24
	h.m.deps.PluginRelaunchable = true
	registered := h.locator()
	stops := make(chan runtime.Locator, 1)
	h.rt.HoldStop(func(loc runtime.Locator) { stops <- loc })

	answered, written, done := h.m.HandleAnswering(h.ctx, RequestRegister{
		Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: 1,
	})

	if refusal := testwait.Receive(t, "the early answer", answered); !errors.Is(refusal, claim.StalePluginContract(1, 24)) {
		t.Fatalf("the early answer = %v, want the stale-plugin refusal naming 1 and 24", refusal)
	}
	if testwait.Holds(testwait.Bounded(t, 300*time.Millisecond, time.Second), testwait.Poll, func() bool { return len(stops) > 0 }) {
		t.Fatalf("the relaunch stopped %+v before the refusal was written out", <-stops)
	}
	written()
	if loc := testwait.Receive(t, "the stop once the refusal is written", stops); loc != registered {
		t.Fatalf("the relaunch stopped %+v, want the process that registered, %+v", loc, registered)
	}
	if err := testwait.Receive(t, "the decision's end", done); !errors.Is(err, claim.StalePluginContract(1, 24)) {
		t.Fatalf("the decision answered %v, want the stale-plugin refusal", err)
	}
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
}

func TestAStaleRegistrationWithNoDeclaredContractNamesIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.m.deps.PluginContract = 24
	h.m.deps.PluginRelaunchable = true

	err := h.handle(RequestRegister{
		Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: 0,
	})
	var refusal claim.Refusal
	if !errors.As(err, &refusal) || refusal != claim.StalePluginContract(0, 24) {
		t.Fatalf("register with no declared contract = %v, want the refusal naming 0 and 24", err)
	}
}

func TestAStaleRegistrationTheReleaseHoldsIsRefusedStaleAndRelaunchesNothing(t *testing.T) {
	h := newHarness(t)
	h.launch()
	h.m.deps.PluginContract = 24
	h.m.deps.PluginRelaunchable = true
	h.m.deps.Store = &heldCheckStore{memStore: h.store, refusal: errReleaseHolds}
	loc := h.locator()
	from := len(h.records.since(0))

	err := h.handle(RequestRegister{
		Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: 1,
	})
	var refusal claim.Refusal
	if !errors.As(err, &refusal) || refusal != claim.StalePluginContract(1, 24) {
		t.Fatalf("register while the release holds the relaunch = %v, want the stale-plugin refusal naming 1 and 24", err)
	}

	h.wantState(StateRegistered)
	h.wantBudgets(Budgets{})
	if c := h.claim(); c.Locator == nil || *c.Locator != loc || c.PluginRelaunchFor != 0 {
		t.Fatalf("the claim records the process %+v and a relaunch made for %d, want the process that registered, %+v, and no relaunch",
			c.Locator, c.PluginRelaunchFor, loc)
	}
	h.wantCalls("Spawn", 1)
	h.wantCalls("Resume", 0)
	h.wantCalls("Stop", 0)
	if got := h.records.levels(staleRelaunchHeldLine); !slices.Equal(got, []slog.Level{slog.LevelInfo}) {
		t.Fatalf("the release's hold of the relaunch is logged at %v, want once at Info", got)
	}
	for _, r := range h.records.since(from) {
		if r.level >= slog.LevelWarn {
			t.Fatalf("the log holds %q at %s; want nothing at Warn or above while the release holds the relaunch", r.message, r.level)
		}
	}
}

func TestACurrentRegistrationClearsPluginRelaunchFor(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.m.deps.PluginContract = 24
	h.m.deps.PluginRelaunchable = true

	if err := h.handle(RequestRegister{
		Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: 1,
	}); err == nil {
		t.Fatal("the stale registration was not refused")
	}
	if claim := h.claim(); claim.PluginRelaunchFor != 24 {
		t.Fatalf("PluginRelaunchFor = %d, want 24", claim.PluginRelaunchFor)
	}

	h.must(RequestRegister{
		Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: 24,
	})
	if claim := h.claim(); claim.PluginRelaunchFor != 0 {
		t.Fatalf("PluginRelaunchFor after a current registration = %d, want 0", claim.PluginRelaunchFor)
	}
}

func TestANoSourceDaemonRecordsAndAcceptsAStaleRegistrationWithoutRelaunching(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.m.deps.PluginContract = 24

	if err := h.handle(RequestRegister{
		Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: 1,
	}); err != nil {
		t.Fatalf("register with no plugin source = %v, want it accepted", err)
	}

	h.wantState(StateRegistered)
	h.wantBudgets(Budgets{})
	if claim := h.claim(); claim.PluginContract != 1 || claim.PluginRelaunchFor != 0 {
		t.Fatalf("claim = %+v, want pluginContract 1 recorded and no relaunch made for it", claim)
	}
	h.wantCalls("Resume", 0)
	h.wantCalls("Spawn", 1)
}
