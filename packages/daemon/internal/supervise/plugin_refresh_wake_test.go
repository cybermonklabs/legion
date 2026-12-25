package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	staleContract   = PodUpdateContract
	refreshContract = PodUpdateContract + 1
)

func refreshParked(t *testing.T) (*harness, WakeWaiting) {
	t.Helper()
	return refreshParkedAt(t, wakeRate, StateReady)
}

func refreshParkedIdle(t *testing.T) (*harness, WakeWaiting) {
	t.Helper()
	return refreshParkedAt(t, wakeRate, StateIdle)
}

const refreshWakeRate = 2 * wakeRate

func refreshParkedAt(t *testing.T, rate int, state ClaimState) (*harness, WakeWaiting) {
	t.Helper()
	h := pacedHarness(t, rate)
	h.reach(state)
	h.m.deps.PluginContract = refreshContract

	h.reportActivity()
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

	waiting := h.wantWaitingWake(WakePluginRefresh)
	if got := h.claim(); got.State != state || got.Locator == nil {
		t.Fatalf("the claim whose refresh waits is %s recording %+v, want %s recording the process it still runs",
			got.State, got.Locator, state)
	}
	return h, waiting
}

func TestTheRefreshLanesRelaunchWaitsUnderTheLanesOwnWakeKind(t *testing.T) {
	t.Parallel()
	h, waiting := refreshParked(t)
	replaced := h.locator()

	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantState(StateLaunching)
	h.wantStarts(h.token, 2)
	if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != replaced {
		t.Fatalf("the refresh's turn replaced %+v, want the process the gate left running, %+v", resume.Previous, replaced)
	}
	if got := h.claim(); got.PluginRelaunchFor != refreshContract {
		t.Fatalf("the claim after the refresh that ran is marked for %d, want %d", got.PluginRelaunchFor, refreshContract)
	}
	h.wantWakeLine(h.token, "kind=plugin-refresh", "waited=true", "waitedFor="+(wakeInterval+wakePart).String())
}

func TestAStaleRegistrationsRelaunchWaitsUnderTheLaunchKind(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	h.m.deps.PluginContract = refreshContract
	h.m.deps.PluginRelaunchable = true
	replaced := h.locator()

	h.reportActivity()
	err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: staleContract})

	var refusal claim.Refusal
	if !errors.As(err, &refusal) || refusal != claim.StalePluginContract(staleContract, refreshContract) {
		t.Fatalf("the stale registration = %v, want the refusal naming %d and %d", err, staleContract, refreshContract)
	}
	waiting := h.wantWaitingWake(WakeLaunch)

	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantStarts(h.token, 2)
	if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != replaced {
		t.Fatalf("the registration's relaunch replaced %+v, want the process it registered from, %+v", resume.Previous, replaced)
	}
	if lines := h.logs.lines("supervise: wake ran", "kind=plugin-refresh"); len(lines) != 0 {
		t.Fatalf("logged %v, want no refresh wake: this relaunch is the claim's own launch", lines)
	}
	h.wantWakeLine(h.token, "kind=launch", "waited=true", "waitedFor="+(wakeInterval+wakePart).String())
}

func TestASuspensionHeldOverTheRefreshsRelaunchEndsAtItsTurn(t *testing.T) {
	t.Parallel()
	h, waiting := refreshParkedAt(t, refreshWakeRate, StateReady)
	stale := h.locator()
	h.must(StreamTurnStart{Claim: h.token})
	if err := h.handle(RequestSuspend{Claim: h.token, Reason: "the operator is draining the daemon", By: SuspendedByOperator}); !suspensionHeld(err) {
		t.Fatalf("the suspend of a claim in a turn answered %v, want the hold for the turn's end", err)
	}
	if wait := waiting.At.Sub(h.clock.Now()); wait >= testStop {
		t.Fatalf("the refresh's turn is %s away and the hold's own deadline %s, want the turn first: this test would read the deadline", wait, testStop)
	}

	h.advance(waiting.At.Sub(h.clock.Now()))

	got := h.claim()
	if got.State != StateSuspended || got.SuspendedBy != SuspendedByOperator || got.Locator != nil {
		t.Fatalf("after the refresh's turn the claim is %s by %q recording %+v, want it suspended by the operator with its process let go",
			got.State, got.SuspendedBy, got.Locator)
	}
	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != stale {
		t.Fatalf("the turn suspended %+v, want the process the refresh was to replace, %+v", suspend.Locator, stale)
	}
	h.wantStarts(h.token, 1)
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the claim names wake %+v, want none: its turn has run", held)
	}
	if got.PluginRelaunchFor != 0 {
		t.Fatalf("the suspended claim is marked for %d, want 0: the refresh replaced no process", got.PluginRelaunchFor)
	}
}

func TestACompactionAskedOverTheRefreshsWaitingRelaunchIsNotTaken(t *testing.T) {
	t.Parallel()
	h, waiting := refreshParked(t)
	stale := h.locator()

	err := h.m.Compact(h.ctx, testCompactInstructions)

	if !errors.Is(err, ErrCompactNotTaken) {
		t.Fatalf("a compaction asked over the refresh's waiting relaunch answered %v, want ErrCompactNotTaken", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if asked := h.conn.Compactions(); len(asked) != 0 {
		t.Fatalf("Oh My Pi was asked %+v, want nothing: the claim was never taken", asked)
	}
	h.wantState(StateReady)
	if h.m.View().Claim.Compacting {
		t.Fatal("the claim reports itself being compacted, want no compaction: the take did not happen")
	}
	if got := h.claim().Locator; got == nil || *got != stale {
		t.Fatalf("the claim records %+v, want the process the refresh replaces, %+v", got, stale)
	}
	h.wantWakeDueAt(waiting)
}

func TestAnObservationOfTheProcessTheRefreshsRelaunchReplacesDecidesNothing(t *testing.T) {
	t.Parallel()
	h, waiting := refreshParked(t)
	stale := h.locator()

	h.observe(runtime.Gone)

	h.wantBudgets(Budgets{})
	h.wantState(StateReady)
	h.wantStarts(h.token, 1)
	if got := h.claim().Locator; got == nil || *got != stale {
		t.Fatalf("the claim records %+v, want the process the refresh replaces, %+v", got, stale)
	}
	h.wantWakeDueAt(waiting)
}

func TestTheProcessTheRefreshsRelaunchReplacesIsNotProbed(t *testing.T) {
	t.Parallel()
	h, waiting := refreshParked(t)
	h.rt.ScriptProbe(fake.ProbeResult{Err: errors.New("the node the pod ran on is unreachable")})

	h.must(StreamClosed{Claim: h.token})

	h.wantCalls("Probe", 0)
	if _, armed := h.m.timers[TimerProbe]; armed {
		t.Fatal("the closed connection armed the probe interval inside the wait, want nothing of the process the refresh replaces")
	}
	h.wantBudgets(Budgets{})
	h.wantWakeDueAt(waiting)
}

func TestAnOperatorsDeliveryOverTheRefreshsParkedRelaunchRunsItNow(t *testing.T) {
	t.Parallel()
	const task = "look at the production check"
	h, _ := refreshParked(t)
	replaced := h.locator()

	h.advance(wakePart)
	h.must(RequestDeliver{Claim: h.token, Task: task})

	h.wantPrompts(0)
	h.wantState(StateLaunching)
	h.wantStarts(h.token, 2)
	if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != replaced {
		t.Fatalf("the relaunch the operator's task ran replaced %+v, want the process the gate left running, %+v",
			resume.Previous, replaced)
	}
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the claim names wake %+v, want none: an operator's task waits for no turn", held)
	}
	if p := h.pending(); p.Task != task || !p.DeliveredAt.IsZero() {
		t.Fatalf("the task is %+v, want %q queued unread: it goes to the process this relaunch starts", p, task)
	}
	h.wantWakeLine(h.token, "kind=plugin-refresh", "waited=true", "waitedFor="+wakePart.String(), "paced=false")

	h.relaunched()

	if sent := h.wantPrompts(1); sent[0].Message != task {
		t.Fatalf("the prompts are %+v, want the operator's task at the process the relaunch started", sent)
	}
}

func TestTheRetryOfARefusedRefreshWaitsUnderTheLanesOwnKind(t *testing.T) {
	t.Parallel()
	h, waiting := refreshParked(t)
	store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.m.deps.Store = store
	h.m.claim.State, h.m.claim.Locator = StateLaunching, nil

	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantStarts(h.token, 1)
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the refused refresh names wake %+v, want none: its wake is spent and its retry waits on the probe interval", held)
	}
	if got := h.claim().PluginRelaunchFor; got != 0 {
		t.Fatalf("the claim after the refused refresh is marked for %d, want no mark: the refusal started no process", got)
	}

	store.failing = false
	queueAhead(h, 4)
	h.advance(testProbe)

	h.wantWaitingWake(WakePluginRefresh)
	if got := h.claim().PluginRelaunchFor; got != 0 {
		t.Fatalf("the claim whose retry waits its turn is marked for %d, want no mark until that turn starts the process", got)
	}

	h.advanceToTurn(h.m)

	h.wantStarts(h.token, 2)
	if got := h.claim().PluginRelaunchFor; got != refreshContract {
		t.Fatalf("the claim after the retry that ran is marked for %d, want %d: the retry is the relaunch this lane owed", got, refreshContract)
	}
	h.wantWakeLine(h.token, "kind=plugin-refresh", "waited=true")
}

func (h *harness) wantRetryRunsUnderTheLanesKind(which string) {
	h.t.Helper()
	queueAhead(h, 4)
	h.advance(testProbe)

	h.wantWaitingWake(WakePluginRefresh)
	h.wantStarts(h.token, 1)

	h.advanceToTurn(h.m)

	h.wantStarts(h.token, 2)
	if got := h.store.load(h.token).PluginRelaunchFor; got != refreshContract {
		h.t.Fatalf("the claim stored after %s is marked for %d, want %d: the retry is the relaunch this lane owed",
			which, got, refreshContract)
	}
	if lines := h.logs.lines(WakeRanMessage, "claim="+string(h.token), "kind=plugin-refresh"); len(lines) != 2 {
		h.t.Fatalf("logged %v, want the lane's own line from the turn whose write failed and from the turn of %s", lines, which)
	}
	if lines := h.logs.lines(WakeRanMessage, "claim="+string(h.token), "kind=launch"); len(lines) != 1 {
		h.t.Fatalf("logged %v, want the one launch-kind wake of this claim, its own first launch in the walk to idle: every wake of it since is this lane's", lines)
	}
}

func refreshRetryArmed(t *testing.T) (*harness, runtime.Locator) {
	t.Helper()
	h, waiting := refreshParkedIdle(t)
	stale := h.locator()
	h.store.fail("PutClaim", errBoom)

	h.advance(waiting.At.Sub(h.clock.Now()))

	if c := h.claim(); c.State != StateLaunching || c.Locator != nil {
		t.Fatalf("the launch whose write failed left the claim %s recording %+v, want %s recording no process",
			c.State, c.Locator, StateLaunching)
	}
	if _, ok := h.m.timers[TimerRelaunch]; !ok {
		t.Fatalf("the launch whose write failed armed %v, want its retry on the probe interval", h.m.timers)
	}
	h.store.fail("PutClaim", nil)
	return h, stale
}

func TestTheRetryOfARefreshWhoseLaunchWriteFailedWaitsUnderTheLanesOwnKind(t *testing.T) {
	t.Parallel()
	h, stale := refreshRetryArmed(t)

	h.wantWakeLine(h.token, "kind=plugin-refresh", "waited=true")
	h.wantStarts(h.token, 1)
	if stops := h.calls("Suspend"); len(stops) == 0 || stops[len(stops)-1].Locator != stale {
		t.Fatalf("stopped %+v, want the stale process this launch let go, %+v", stops, stale)
	}

	h.wantRetryRunsUnderTheLanesKind("the retry that ran")
}

func TestTheLaunchAfterARefreshRetryTheLifecycleRefusedIsCountedAsNoRefresh(t *testing.T) {
	t.Parallel()
	h, _ := refreshRetryArmed(t)
	store := &refusableCheckLaunchStore{memStore: h.store, refuse: true}
	h.m.deps.Store = store

	h.advance(testProbe)

	if c := h.claim(); c.State != StateSuspended || c.SuspendedBy != SuspendedByDaemon {
		t.Fatalf("the refused retry left the claim %s suspended by %q, want %s by %q: the tree's close retires it",
			c.State, c.SuspendedBy, StateSuspended, SuspendedByDaemon)
	}
	if intent := h.m.pluginRelaunch; intent != nil {
		t.Fatalf("the machine holds the relaunch intent %+v after the refused retry, want none: nothing of this lane outlives the decision that held it", *intent)
	}

	store.refuse = false
	queueAhead(h, 4)
	h.must(RequestRuleResume{Claim: h.token, Reason: "it owns its issue's phase"})

	h.wantWaitingWake(WakeLaunch)

	h.advanceToTurn(h.m)

	h.wantStarts(h.token, 2)
	h.wantWakeLine(h.token, "kind=launch", "waited=true")
	if lines := h.logs.lines(WakeRanMessage, "claim="+string(h.token), "kind=plugin-refresh"); len(lines) != 1 {
		t.Fatalf("logged %v, want the one line of the refresh turn whose write failed: the resume's launch is none of this lane's", lines)
	}
}

func TestTheRetryOfARefreshRefusedASecondTimeWaitsUnderTheLanesOwnKind(t *testing.T) {
	t.Parallel()
	h, _ := refreshRetryArmed(t)
	store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.m.deps.Store = store

	h.advance(testProbe)

	h.wantStarts(h.token, 1)
	if c := h.claim(); c.State != StateLaunching || c.Locator != nil {
		t.Fatalf("the refused retry left the claim %s recording %+v, want %s recording no process",
			c.State, c.Locator, StateLaunching)
	}
	if _, ok := h.m.timers[TimerRelaunch]; !ok {
		t.Fatalf("the refused retry armed %v, want the second retry on the probe interval", h.m.timers)
	}
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the refused retry names wake %+v, want none: a refused launch raises none", held)
	}

	store.failing = false
	h.wantRetryRunsUnderTheLanesKind("the second retry that ran")
}

func TestTheRetryOfARefusedRefreshTurnRefusedAgainWaitsUnderTheLanesOwnKind(t *testing.T) {
	t.Parallel()
	h, _ := refreshRetryArmed(t)
	queueAhead(h, 4)

	h.advance(testProbe)

	h.wantWaitingWake(WakePluginRefresh)

	store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.m.deps.Store = store

	h.advanceToTurn(h.m)

	h.wantStarts(h.token, 1)
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the refused turn names wake %+v, want none: its wake is spent and its retry waits on the probe interval", held)
	}
	if _, ok := h.m.timers[TimerRelaunch]; !ok {
		t.Fatalf("the refused turn armed %v, want its retry on the probe interval", h.m.timers)
	}

	h.advance(testProbe)

	h.wantStarts(h.token, 1)
	if c := h.claim(); c.State != StateLaunching || c.Locator != nil {
		t.Fatalf("the retry refused again left the claim %s recording %+v, want %s recording no process",
			c.State, c.Locator, StateLaunching)
	}
	if _, ok := h.m.timers[TimerRelaunch]; !ok {
		t.Fatalf("the retry refused again armed %v, want the second retry on the probe interval", h.m.timers)
	}
	if intent := h.m.pluginRelaunch; intent != nil {
		t.Fatalf("the machine holds the relaunch intent %+v after the second refusal, want none: the retry carries it in a closure of its own", *intent)
	}

	store.failing = false
	h.wantRetryRunsUnderTheLanesKind("the second retry that ran")
}
