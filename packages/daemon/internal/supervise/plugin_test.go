package supervise

// A claim whose recorded plugin contract is one the daemon does not serve (ServesPlugin) — a post
// of the daemon's pass reaching it out of a turn, or registering again still stale after its first relaunch — is
// relaunched onto the current plugin the way one holding a moved address is (repoint): these
// tests pin that it is relaunched at once through the launch path a death uses, charged nothing
// the first time, charged as any launch failure the next time the relaunch was already made for
// this daemon's contract and still did not land on it, ignored while a claim is still launching
// (its own registration decides it), and that a current registration clears the mark the relaunch
// left. Which claims the pass posts, and the relaunch a task raises, are the state table's
// (TestAStaleClaimInEveryStateAndEvent).

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// A post that reaches a claim registered or later and out of a turn, on a plugin contract the
// daemon does not serve — the controller's, or a claim whose turn ended after the pass posted it —
// relaunches it at once, charged nothing: the process did nothing wrong, it simply predates this
// daemon's plugin. The relaunch resumes the recorded session, since every one of these states has
// already registered one, at the next generation. A claim in a turn is the one state this is not
// true of — its relaunch waits for that turn
// (TestAStalePluginBelowTheUpdateContractIsRelaunchedWhenItsTurnEnds) — so it is not in this list.
// The fake refuses a Resume over a process nothing stopped, as the tmux runtime does once its stop
// grace is spent (fake.Runtime.RefuseRunningPrevious), so the relaunch's one resume comes up only
// because the relaunch stopped the stale process first.
func TestAStalePluginRelaunchesTheClaimChargingNothing(t *testing.T) {
	for _, state := range []ClaimState{StateRegistered, StateReady, StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			stale := h.locator()
			h.m.deps.PluginContract, h.m.deps.PluginFloor = 25, 25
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
			if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != stale {
				t.Fatalf("suspended %+v, want the stale process %+v", suspend.Locator, stale)
			}
			if methods := h.rt.Methods(); slices.Index(methods, "Suspend") > slices.Index(methods, "Resume") {
				t.Fatalf("the runtime saw %v, want the stale process suspended before the resume", methods)
			}
		})
	}
}

// A claim found stale while the daemon's own comparison has already been settled by a registration
// that landed between the boot's post and this decision is left alone: the recheck inside
// refreshPlugin is exactly what makes that safe.
func TestAStalePluginAlreadyCurrentDoesNothing(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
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

// The project controller found stale in a turn keeps that turn, as every working session does:
// its relaunch waits for the turn's end and runs there, charged nothing. Its agent registered on
// the harness's floor, on a daemon that can relaunch onto a plugin, and is served; then a release
// raises the floor and the daemon's contract one above it, and the daemon's pass posts it.
func TestAStaleControllerInATurnIsRelaunchedAtItsTurnsEnd(t *testing.T) {
	h := newBareHarness(t)
	c := controllerClaim()
	h.token = c.Token
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.m.deps.PluginRelaunchable = true
	h.launch()
	h.connect()
	registered := h.m.deps.PluginFloor
	h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: registered})
	h.ready()
	h.must(RequestDeliver{Claim: h.token, Task: "Legion controller start"})
	h.must(StreamTurnStart{Claim: h.token})
	sent := h.wantPrompts(1)[0].DeliveryID
	h.m.deps.PluginContract, h.m.deps.PluginFloor = registered+1, registered+1
	if err := h.handle(StalePlugin{Claim: h.token, Trigger: "sweep"}); err != nil {
		t.Fatalf("StalePlugin in a turn = %v, want nil", err)
	}
	h.wantState(StateWorking)
	h.wantCalls("Resume", 0)
	if p := h.pending(); p.Interrupted || p.ID != sent || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending while the turn runs = %+v, want the task the turn confirmed, untouched", p)
	}

	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	h.wantCalls("Resume", 1)
	if lines := h.logs.lines("relaunching it onto the current plugin", "trigger=sweep"); len(lines) != 1 {
		t.Fatalf("logged %v, want one relaunching line naming the sweep that found the controller", lines)
	}
}

// A claim whose plugin speaks a contract below this daemon's own but at or above the floor is
// served as it is: a post of the daemon's pass relaunches nothing, a task is sent to it, and its
// registration is accepted. One below the floor is stale: its registration is relaunched and
// refused, naming both contracts. The harness's floor is its own contract, 24; the daemon here
// speaks 25, one entry later.
func TestAPluginAtOrAboveTheFloorIsServedAndOneBelowItIsStale(t *testing.T) {
	t.Run("at the floor", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		h.m.deps.PluginContract = 25
		h.m.deps.PluginRelaunchable = true

		if err := h.handle(StalePlugin{Claim: h.token, Trigger: "sweep"}); err != nil {
			t.Fatalf("StalePlugin at the floor = %v, want nil", err)
		}
		h.wantState(StateIdle)
		h.wantCalls("Resume", 0)

		h.must(RequestDeliver{Claim: h.token, Task: "review the pull request"})
		h.wantPrompts(2)
		h.wantCalls("Resume", 0)

		h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
			CapabilityHash: []byte("capability"), PluginContract: 24})
		h.wantCalls("Resume", 0)
		h.wantBudgets(Budgets{})
	})
	t.Run("below the floor", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		h.m.deps.PluginContract = 25
		h.m.deps.PluginRelaunchable = true
		generation := h.generation()

		err := h.handle(RequestRegister{Claim: h.token, Generation: generation, Session: session, SessionFile: sessionFile,
			CapabilityHash: []byte("capability"), PluginContract: 23})
		var refusal claim.Refusal
		if !errors.As(err, &refusal) || refusal != claim.StalePluginRegistration(23, 25) {
			t.Fatalf("a registration below the floor = %v, want the stale-plugin refusal naming 23 and 25", err)
		}
		h.wantState(StateLaunching)
		h.wantCalls("Resume", 1)
		h.wantBudgets(Budgets{})
		if c := h.claim(); c.Generation != generation+1 || c.PluginRelaunchFor != 25 {
			t.Fatalf("claim after the registration below the floor = %+v, want relaunched at generation %d for contract 25", c, generation+1)
		}
	})
}

// A held suspension — the workflow asked to suspend a working claim, and the machine is waiting
// for its turn to end before it acts — no longer sends a stale process to its relaunch where it
// stands. The relaunch waits for the turn as every other worker's does (holdStaleRelaunch), and
// the turn's end runs the suspension rather than the relaunch (turnEnded): the process the
// relaunch would have replaced is stopped there anyway, and the claim's next resume launches on
// the current plugin. So the hold costs the suspension nothing and keeps the turn the relaunch
// would have cut, which is the one thing this lane waits for a turn to protect. Nothing is
// charged either way.
func TestAStalePluginWithAHeldSuspensionSuspendsTheClaimAtItsTurnsEndChargingNothing(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: testToken})
	loc := h.locator()
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByDaemon}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn = %v, want ErrSuspendHeld", err)
	}
	h.m.deps.PluginContract, h.m.deps.PluginFloor = 25, 25

	if err := h.handle(StalePlugin{Claim: h.token}); err != nil {
		t.Fatalf("StalePlugin while held = %v, want nil", err)
	}

	h.wantState(StateWorking)
	h.wantCalls("Suspend", 0)
	h.wantCalls("Resume", 0)
	if h.m.staleRelaunch == nil {
		t.Fatal("no relaunch waits for the turn: the stale process was decided where it stood")
	}

	h.must(StreamTurnEnd{Claim: testToken})

	h.wantState(StateSuspended)
	h.wantBudgets(Budgets{})
	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != loc {
		t.Fatalf("suspended %+v, want the stale process %+v", suspend.Locator, loc)
	}
	h.wantCalls("Resume", 0)
	if claim := h.claim(); claim.SuspensionHeld {
		t.Fatalf("claim %+v after the turn's end, want the held suspension ended", claim)
	}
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

// A relaunch the launch path refuses (a reserved tree cleanup, the same refusal
// relaunchAfterFailure already pays for before its charge) leaves a stale claim exactly as it
// found it: refreshPlugin's own checkLaunch runs before the Warn, the PluginRelaunchFor mark, and
// the turn's interruption, so the refused attempt changes nothing. The claim here is in a task's
// turn, so the refusal is met where the relaunch now runs — at the turn's end, the refused attempt
// leaving the claim idle on the stale contract — and the post that found it mid-turn refuses
// nothing, because it only records that the relaunch waits. Once the refusal clears, the claim's
// next task relaunches it for real (sendPending, StaleTask). The claim is restored with its turn's
// result recorded (Delivery.Ran), so that end retires the task and runs the held relaunch: a
// restored confirmation with no recorded result would hold both for that result first.
func TestAStalePluginRefusedByTheLaunchPathChangesNothing(t *testing.T) {
	h := newBareHarness(t)
	c := fixture(StateWorking)
	c.PluginContract = 1
	c.Pending.Ran = true
	c.LastTurnStart = epoch
	if err := h.store.PutClaim(h.ctx, c); err != nil {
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
	if p := h.pending(); p.Interrupted || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending while the turn runs = %+v, want the confirmed delivery untouched", p)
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
	h.conns.Register(h.token, h.conn)
	if err := h.handle(RequestDeliver{Claim: h.token, Task: "review the pull request", ID: "outbox:42", Row: 42, Generation: 7}); err != nil {
		t.Fatalf("a task once the refusal clears = %v, want nil", err)
	}
	h.wantState(StateLaunching)
	if claim := h.claim(); claim.PluginRelaunchFor != 24 || claim.Generation != 4 {
		t.Fatalf("claim after the task's relaunch = %+v, want PluginRelaunchFor 24 at generation 4", claim)
	}
	h.wantCalls("Resume", 1)
	if lines := h.logs.lines("relaunching it onto the current plugin", "trigger=task"); len(lines) != 1 {
		t.Fatalf("logged %v, want exactly one relaunching line, the task's, once the refusal clears", lines)
	}
}

// A claim still launching, or otherwise with no process registered to compare, is left to its own
// registration: the boot never posts it this event (the daemon package's own test covers that), and
// the table row ignores it outright for every other state besides the four live states above.
func TestAStalePluginIsIgnoredWhileLaunchingOrGone(t *testing.T) {
	for _, state := range []ClaimState{
		StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected,
		StateSuspended, StateFailed, StateRetired,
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

// A registration whose plugin still differs from the daemon's is relaunched at once, uncharged the
// first time (the claim's last relaunch was made for no contract, or an earlier one), and charged
// as any launch failure the next time it is still the daemon's own contract the claim's last
// relaunch was made for — a plugin or an image the relaunch put the process on is itself behind
// this daemon — until the launch budget ends it in failed. Every one is answered with the refusal
// naming both contracts.
func TestAStaleRegistrationRelaunchesOnceUnchargedThenChargesUntilFailed(t *testing.T) {
	h := newHarness(t)
	h.launch()
	h.m.deps.PluginContract = 24
	h.m.deps.PluginRelaunchable = true
	h.m.deps.Limits.LaunchFailures = 2
	// Each relaunch replaces a process that still runs, which the fake waits out as the tmux runtime
	// does (fake.Runtime.RefuseRunningPrevious): a relaunch that did not stop it first would charge a
	// launch failure of its own on top of the one the second registration is charged.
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
		if !errors.As(err, &refusal) || refusal != claim.StalePluginRegistration(1, 24) {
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
	h.wantState(StateFailed)
}

// A stale registration's refusal goes out to a caller that waits for an answer settled early, and
// the relaunch stops the process that registered only once that caller has written the refusal
// out (answerEarly, Machine.HandleAnswering), so the agent in that process is sent why it is
// replaced before it is stopped. The wait's own bound runs on the machine's clock, which this
// harness does not move, so here only the write lets the stop go. That the stop does not come
// first is read over 300 ms of real time, long past the few milliseconds after its answer at which
// a relaunch that did not wait for the write asks for it on an in-memory store and the fake
// runtime.
func TestAStaleRegistrationsRelaunchStopsTheProcessOnlyOnceTheRefusalIsWritten(t *testing.T) {
	h := newHarness(t)
	h.launch()
	h.m.deps.PluginContract = 24
	h.m.deps.PluginRelaunchable = true
	registered := h.locator()
	stops := make(chan runtime.Locator, 1)
	h.rt.HoldSuspend(func(loc runtime.Locator) { stops <- loc })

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

// A registration whose plugin declares no contract at all is the same refusal, worded for it.
func TestAStaleRegistrationWithNoDeclaredContractNamesIt(t *testing.T) {
	h := newHarness(t)
	h.launch()
	h.m.deps.PluginContract = 24
	h.m.deps.PluginRelaunchable = true

	err := h.handle(RequestRegister{
		Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: 0,
	})
	var refusal claim.Refusal
	if !errors.As(err, &refusal) || refusal != claim.StalePluginRegistration(0, 24) {
		t.Fatalf("register with no declared contract = %v, want the refusal naming 0 and 24", err)
	}
}

// A registration that records the daemon's own contract clears whatever PluginRelaunchFor an
// earlier stale relaunch left: the claim remembers only the contract its last relaunch was made
// for, and a current registration means that relaunch landed.
func TestACurrentRegistrationClearsPluginRelaunchFor(t *testing.T) {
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

// A daemon that knows no plugin source to relaunch a stale process onto (PluginRelaunchable false:
// a Kubernetes daemon with no runtime.kubernetes.plugins and no linked pair) records the
// registration and accepts it, relaunching and refusing nothing — the degraded mode LEGION-164's
// boot would otherwise burn every live claim's launch budget on at the first boot on the release.
func TestANoSourceDaemonRecordsAndAcceptsAStaleRegistrationWithoutRelaunching(t *testing.T) {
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
