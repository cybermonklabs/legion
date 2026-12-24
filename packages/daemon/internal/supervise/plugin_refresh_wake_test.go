package supervise

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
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
	h.deps.PluginContract, h.m.deps.PluginContract = refreshContract, refreshContract
	h.queueRefreshWork()

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

	waiting := h.wantWaitingWake(WakePluginRefresh)
	if got := h.claim(); got.State != state || got.Locator == nil {
		t.Fatalf("the claim whose refresh waits is %s recording %+v, want %s recording the process it still runs",
			got.State, got.Locator, state)
	}
	return h, waiting
}

func (h *harness) queueRefreshWork() {
	h.t.Helper()
	h.queueRefreshTask(RequestDeliver{Claim: h.token, Task: "work left before refresh"})
}

func (h *harness) queueRefreshTask(d RequestDeliver) {
	h.t.Helper()
	h.m.deps.PluginRelaunchable = true
	d.MinPluginContract = h.m.deps.PluginContract
	if err := h.insideDecision(h.m, func() error { return h.m.queue(h.ctx, d) }); err != nil {
		h.t.Fatalf("queue the refresh's marked work before the sweep: %v", err)
	}
}

func TestARefreshWhoseWorkIsNoLongerOwedKeepsTheProcess(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	kept := h.locator()
	stands := true
	h.m.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return stands, nil }
	h.m.deps.PluginContract = refreshContract
	h.queueRefreshTask(RequestDeliver{Claim: h.token, ID: "outbox:42", Task: "work the step", Phase: phase.Implementing, Generation: 7})
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	waiting := h.wantWaitingWake(WakePluginRefresh)

	stands = false
	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantState(StateReady)
	h.wantCalls("Resume", 0)
	h.wantCalls("Stop", 0)
	if got := h.locator(); got != kept {
		t.Fatalf("the wake replaced %v with %v after its work ended", kept, got)
	}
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

func TestAMarkedDeliverysRelaunchWaitsUnderTheLaunchKind(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	h.m.deps.PluginContract = refreshContract
	h.m.deps.PluginRelaunchable = true
	replaced := h.locator()

	h.must(RequestDeliver{Claim: h.token, Task: "work requiring the new contract", MinPluginContract: refreshContract})
	waiting := h.wantWaitingWake(WakeLaunch)

	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantStarts(h.token, 2)
	if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != replaced {
		t.Fatalf("the task's relaunch replaced %+v, want the original process %+v", resume.Previous, replaced)
	}
	if lines := h.logs.lines("supervise: wake ran", "kind=plugin-refresh"); len(lines) != 0 {
		t.Fatalf("logged %v, want no refresh wake: this relaunch is the claim's own launch", lines)
	}
	h.wantWakeLine(h.token, "kind=launch", "waited=true", "waitedFor="+(wakeInterval+wakePart).String())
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

func TestAnOperatorDeliveryCannotRunOverAnAlreadyOwedRefresh(t *testing.T) {
	t.Parallel()
	const task = "look at the production check"
	h, waiting := refreshParked(t)
	replaced := h.locator()

	h.advance(wakePart)
	if err := h.handle(RequestDeliver{Claim: h.token, Task: task}); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("operator delivery = %v, want the occupied delivery slot refusal", err)
	}
	h.wantWakeDueAt(waiting)
	h.wantStarts(h.token, 1)
	h.advance(waiting.At.Sub(h.clock.Now()))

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
	if p := h.pending(); p.Task != "work left before refresh" || p.MinPluginContract != refreshContract || !p.DeliveredAt.IsZero() {
		t.Fatalf("the pending delivery changed underneath the refresh: %+v", p)
	}
	h.wantWakeLine(h.token, "kind=plugin-refresh", "waited=true", "paced=true")

	h.relaunched()

	if sent := h.wantPrompts(1); !strings.HasSuffix(sent[0].Message, "\n\nwork left before refresh") {
		t.Fatalf("the prompts are %+v, want the originally owed task, not the operator's replacement", sent)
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
	if stops := h.calls("Stop"); len(stops) == 0 || stops[len(stops)-1].Locator != stale {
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

	if c := h.claim(); c.State != StateQueued || c.Locator != nil {
		t.Fatalf("the refused retry left the claim %s recording %+v, want %s with no process: the tree's close ends it",
			c.State, c.Locator, StateQueued)
	}
	if intent := h.m.pluginRelaunch; intent != nil {
		t.Fatalf("the machine holds the relaunch intent %+v after the refused retry, want none: nothing of this lane outlives the decision that held it", *intent)
	}

	store.refuse = false
	queueAhead(h, 4)
	h.must(RequestSpawn{Claim: h.token})

	h.wantWaitingWake(WakeLaunch)

	h.advanceToTurn(h.m)

	h.wantStarts(h.token, 2)
	h.wantWakeLine(h.token, "kind=launch", "waited=true")
	if lines := h.logs.lines(WakeRanMessage, "claim="+string(h.token), "kind=plugin-refresh"); len(lines) != 1 {
		t.Fatalf("logged %v, want the one line of the refresh turn whose write failed: the start's launch is none of this lane's", lines)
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

// A claim posted while it is idle and in a turn when that relaunch's wake runs is relaunched not
// at all. The wake is spent, and the claim keeps the turn and the task that waited for the
// relaunch, which a turn a wake can be tens of minutes late for must not cut (refreshOverturned,
// runWake). That turn's end then sends the task, and the task raises the claim's relaunch of its
// own, under the launch kind (sendPending, StaleTask): no pass posts an idle stale claim again.
//
// The negative control is the re-read taken out of runWake: the turn is then cut by a relaunch
// raised while the claim was idle, and this test reads it at the state, at the starts and at the
// task the claim no longer holds.
func TestARefreshWhoseClaimIsInATurnAtItsTurnRelaunchesNothingAndItsTaskRelaunchesItWhenTheTurnEnds(t *testing.T) {
	const next = "review the pull request"
	h := pacedHarness(t, wakeRate)
	h.reach(StateIdle)
	h.m.deps.PluginContract = refreshContract
	h.m.deps.PluginRelaunchable = true
	kept := h.locator()
	h.queueRefreshTask(RequestDeliver{Claim: h.token, Task: next, ID: "outbox:42", Row: 42, Generation: 7})

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	waiting := h.wantWaitingWake(WakePluginRefresh)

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
	if lines := h.logs.lines(staleDroppedLine, "kind=plugin-refresh"); len(lines) != 1 {
		t.Fatalf("the aborted refresh logged %v, want one line saying why it relaunched nothing", lines)
	}

	h.mustQuiet(StreamTurnEnd{Claim: h.token})

	h.wantWaitingWake(WakeLaunch)
	if lines := h.logs.lines(staleRelaunchLine, "trigger=task"); len(lines) != 1 {
		t.Fatalf("relaunch lines of the task = %q, want one", lines)
	}
}

// A claim that registered on this daemon's own contract while its relaunch waited is relaunched
// by that wake not at all: there is nothing left to replace, and replacing it would cost the claim
// its process and the task it holds for a fact that is already fixed. The claim is left watched
// exactly as the lifecycle refusal beside it leaves one (watchAgain): the bound the acknowledged
// prompt waits for its turn on, which the park disarmed, is armed again, so a prompt the agent
// read and never turned on still fails rather than waiting for ever.
//
// The negative control is the re-read taken out of runWake: the claim's process is then replaced
// for a contract it already speaks, which this test reads at the starts and at the mark the
// relaunch would have written.
func TestARefreshWhoseClaimRegisteredCurrentInsideTheWaitRelaunchesNothing(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	h.m.deps.PluginContract = refreshContract
	h.m.deps.PluginRelaunchable = true
	kept := h.locator()

	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", Row: 7, MinPluginContract: h.deps.PluginContract})
	acked := h.wantPrompts(1)[0].DeliveryID
	h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract - 1})

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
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
