package supervise

// A claim whose recorded plugin contract differs from the daemon's — re-adopted at boot with an
// earlier daemon's contract (or none at all), or registering again still stale after its first
// relaunch — is relaunched onto the current plugin the way one holding a moved address is
// (repoint): these tests pin that it is relaunched at once through the launch path a death uses,
// charged nothing the first time, charged as any launch failure the next time the relaunch was
// already made for this daemon's contract and still did not land on it, ignored while a claim is
// still launching (its own registration decides it), and that a current registration clears the
// mark the relaunch left.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// A stale process with work can resume the recorded session without charging
// a launch failure. The old process must stop before the new one starts.
func TestAStalePluginRelaunchesTheClaimChargingNothing(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateRegistered, StateReady, StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			stale := h.locator()
			h.m.deps.PluginContract = 25
			h.rt.RefuseRunningPrevious = true
			h.queueRefreshWork()

			if err := h.handle(StalePlugin{Claim: h.token}); err != nil {
				t.Fatalf("StalePlugin while %s = %v, want nil", state, err)
			}
			if state == StateRegistered {
				h.wantState(state)
				h.wantCalls("Resume", 0)
				return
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

// A claim found stale while the daemon's own comparison has already been settled by a registration
// that landed between the boot's post and this decision is left alone: the recheck inside
// refreshPlugin is exactly what makes that safe.
func TestAStalePluginAlreadyCurrentDoesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.queueRefreshWork()
	// m.deps.PluginContract stays at the harness default, which register() above already recorded
	// for the claim: it is current from the start.

	if err := h.handle(StalePlugin{Claim: h.token}); err != nil {
		t.Fatalf("StalePlugin while current = %v, want nil", err)
	}

	h.wantState(StateReady)
	h.wantBudgets(Budgets{})
	h.wantCalls("Resume", 0)
	h.wantCalls("Spawn", 1)
}

// A release does not interrupt a controller's turn or replace the process
// after the turn completes its only task.
func TestAReleaseDoesNotInterruptTheControllersTaskTurn(t *testing.T) {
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
	h.m.deps.PluginContract = 25

	if err := h.handle(StalePlugin{Claim: h.token}); err != nil {
		t.Fatalf("StalePlugin mid-turn = %v, want nil", err)
	}

	h.wantState(StateWorking)
	h.wantCalls("Resume", 0)
	if p := h.pending(); p.Interrupted || p.ID != sent || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after release = %+v, want task %s still in its original turn", p, sent)
	}
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	h.wantCalls("Resume", 0)
	h.wantBudgets(Budgets{})
}

// refusableCheckLaunchStore wraps memStore's CheckLaunch so a test can make the launch path's
// lifecycle recheck refuse on demand, the same way a reserved tree cleanup refuses a live launch.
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

// If tree cleanup refuses a refresh at the end of a turn, the claim keeps
// the work waiting behind the turn. A later sweep can use that same work.
func TestAStalePluginRefusedByTheLaunchPathChangesNothing(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := fixture(StateWorking)
	c.PluginContract = 1
	c.Pending = &Delivery{ID: "outbox:42", Task: "continue the plan", MinPluginContract: 24, QueuedAt: epoch}
	c.LastTurnStart = epoch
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
	h.m.deps.PluginRelaunchable = true

	if err := h.handle(StalePlugin{Claim: h.token, Trigger: "boot"}); err != nil {
		t.Fatalf("StalePlugin while the turn runs = %v, want nil: the relaunch waits for the turn", err)
	}
	h.wantState(StateWorking)
	if p := h.pending(); p.Interrupted || p.ID != "outbox:42" {
		t.Fatalf("pending while the turn runs = %+v, want the queued delivery untouched", p)
	}
	h.wantCalls("Resume", 0)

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
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	h.wantState(StateLaunching)
	if claim := h.claim(); claim.PluginRelaunchFor != 24 || claim.Generation != 4 {
		t.Fatalf("claim after the task's relaunch = %+v, want PluginRelaunchFor 24 at generation 4", claim)
	}
	h.wantCalls("Resume", 1)
	if lines := h.logs.lines("relaunching it onto the current plugin", "trigger=sweep"); len(lines) != 1 {
		t.Fatalf("logged %v, want exactly one refresh after the refusal clears", lines)
	}
}

// A claim still launching, or otherwise with no process registered to compare, is left to its own
// registration: the boot never posts it this event (the daemon package's own test covers that), and
// the table row ignores it outright for every other state besides the four live states above.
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

// A direct launch whose work names a minimum plugin contract can register below it (R43): the
// registration stands on the contract it declared, none included, on the process that registered.
// Nothing is failed, charged, stopped or launched, by the registration, by the same process
// registering again or by its ready. The work's delivery decides a restart
// (TestARegistrationBelowItsPendingWorkTakesOneRestartForThatWork).
func TestAMarkedLaunchRegisteringBelowItsFloorIsAccepted(t *testing.T) {
	t.Parallel()
	for _, declared := range []int{1, 0} {
		t.Run(fmt.Sprintf("declared contract %d", declared), func(t *testing.T) {
			h := newHarness(t)
			h.m.deps.PluginContract = 24
			h.m.deps.PluginRelaunchable = true
			h.must(RequestSpawn{Claim: h.token, Start: StartWork{MinPluginContract: 24}})
			registered := h.locator()
			register := RequestRegister{
				Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
				CapabilityHash: []byte("capability"), PluginContract: declared,
			}

			if err := h.handle(register); err != nil {
				t.Fatalf("register on contract %d below the launch's floor 24 = %v, want it accepted", declared, err)
			}
			h.wantState(StateRegistered)
			if c := h.claim(); c.PluginContract != declared || c.Session != session || c.Locator == nil || *c.Locator != registered {
				t.Fatalf("claim after the registration = %+v, want contract %d recorded for session %s on the process %+v that registered",
					c, declared, session, registered)
			}
			h.must(register)
			h.ready()

			h.wantState(StateReady)
			h.wantNoFailure()
			h.wantBudgets(Budgets{})
			h.wantCalls("Stop", 0)
			h.wantCalls("Resume", 0)
			h.wantCalls("Spawn", 1)
			if c := h.claim(); c.PluginContract != declared || c.Locator == nil || *c.Locator != registered {
				t.Fatalf("claim after its ready = %+v, want contract %d on the process %+v that registered", c, declared, registered)
			}
		})
	}
}

// A launch whose pending work names a minimum plugin contract can register below it (R43). Where
// that work still stands, its ready sends it to no process: the process on the older plugin is
// restarted once onto this daemon's plugin, holding the same delivery, and a replacement that
// still registers below the minimum is accepted, ready and restarted no more, by its ready or by
// a repeated registration; the work stays owed. Where the work no longer stands, the
// registration and the ready restart nothing.
func TestARegistrationBelowItsPendingWorkTakesOneRestartForThatWork(t *testing.T) {
	t.Parallel()
	for _, stands := range []bool{false, true} {
		t.Run(fmt.Sprintf("pending step stands=%t", stands), func(t *testing.T) {
			h := newHarness(t)
			h.m.deps.PluginRelaunchable = true
			h.launch()
			h.connect()
			h.must(RequestDeliver{Claim: h.token, ID: "outbox:task", Task: "marked step",
				Phase: phase.Implementing, Generation: 7, MinPluginContract: h.deps.PluginContract})
			h.m.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return stands, nil }
			older := RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
				SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract - 1}

			if err := h.handle(older); err != nil {
				t.Fatalf("registration below the pending work's floor = %v, want it accepted", err)
			}
			h.wantState(StateRegistered)
			h.ready()
			h.wantPrompts(0)
			h.wantNoFailure()
			h.wantBudgets(Budgets{})
			if !stands {
				h.wantState(StateReady)
				h.wantCalls("Resume", 0)
				return
			}

			h.wantState(StateLaunching)
			h.wantCalls("Resume", 1)
			if got := h.pending(); got.ID != "outbox:task" || !got.ConfirmedAt.IsZero() {
				t.Fatalf("the restart holds %+v, want the same delivery outbox:task unconfirmed", got)
			}
			if got := h.claim().PluginRelaunchFor; got != h.deps.PluginContract {
				t.Fatalf("the restart is marked for %d, want %d", got, h.deps.PluginContract)
			}

			h.connect()
			older.Generation = h.generation()
			if err := h.handle(older); err != nil {
				t.Fatalf("the replacement's registration below the pending work's floor = %v, want it accepted", err)
			}
			h.ready()
			h.must(older)

			h.wantState(StateReady)
			h.wantCalls("Resume", 1)
			h.wantPrompts(0)
			h.wantNoFailure()
			h.wantBudgets(Budgets{})
			if got := h.pending(); got.ID != "outbox:task" || !got.ConfirmedAt.IsZero() || got.MinPluginContract != h.deps.PluginContract {
				t.Fatalf("after the replacement's ready the claim holds %+v, want the same marked delivery outbox:task still owed", got)
			}
			if got := h.claim().PluginRelaunchFor; got != h.deps.PluginContract {
				t.Fatalf("after the replacement's ready the claim is marked for %d, want %d: the restart for this work has run",
					got, h.deps.PluginContract)
			}
		})
	}
}

// The refresh mark describes the new attempt until it reaches ready.
func TestACompletedRefreshClearsItsLaunchMark(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.m.deps.PluginContract = h.deps.PluginContract + 1
	h.queueRefreshWork()
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	if c := h.claim(); c.PluginRelaunchFor != h.m.deps.PluginContract {
		t.Fatalf("the new attempt's refresh mark = %d, want %d", c.PluginRelaunchFor, h.m.deps.PluginContract)
	}
	h.connect()

	h.must(RequestRegister{
		Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: h.m.deps.PluginContract,
	})
	h.ready()
	if claim := h.claim(); claim.PluginRelaunchFor != 0 {
		t.Fatalf("PluginRelaunchFor after a current registration = %d, want 0", claim.PluginRelaunchFor)
	}
}

// A daemon that knows no plugin source to relaunch a stale process onto (PluginRelaunchable false:
// a Kubernetes daemon with no runtime.kubernetes.plugins and no linked pair) records the
// registration and accepts it, relaunching and refusing nothing — the degraded mode LEGION-164's
// boot would otherwise burn every live claim's launch budget on at the first boot on the release.
func TestANoSourceDaemonRecordsAndAcceptsAStaleRegistrationWithoutRelaunching(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.m.deps.PluginContract = 24
	// PluginRelaunchable is left at its zero value, false: the daemon knows no plugin source.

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
