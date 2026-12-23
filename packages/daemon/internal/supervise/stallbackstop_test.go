package supervise

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const backstopBound = 4*time.Hour + 5*time.Minute + 2*2*time.Minute

func (h *harness) backstop(last time.Time) StallBackstop {
	return h.backstopOf(last, h.store.step(h.token))
}

func (h *harness) backstopOf(last time.Time, step StepRecord) StallBackstop {
	return StallBackstop{Claim: h.token, Bound: backstopBound, Deadline: last.Add(backstopBound), Step: step}
}

func backstopReports(t *testing.T) (*harness, *[]StallBackstopStop) {
	t.Helper()
	h := newBareHarness(t)
	stops := &[]StallBackstopStop{}
	h.deps.StallBackstopped = func(_ Claim, stop StallBackstopStop) { *stops = append(*stops, stop) }
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h, stops
}

// workingOnATask walks the claim to a turn that took a delivered task and reports the id of that
// task, which is the task the claim is serving.
func (h *harness) workingOnATask(task string) string {
	h.t.Helper()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: task})
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.wantState(StateWorking)
	return h.wantPrompts(1)[0].DeliveryID
}

func TestTheBackstopEndsAStalledTurnAndLeavesTheTaskOwed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	sent := h.workingOnATask("implement the plan")
	h.advance(time.Minute)
	h.stepped("bash", "toolu_turn1_0", toolArgs, false)
	last := h.clock.Now()
	h.advance(backstopBound + time.Minute)

	h.must(h.backstop(last))

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	if p := h.pending(); !p.Interrupted || p.ID != sent || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the backstop = %+v, want the task %s taken back, unconfirmed and interrupted", p, sent)
	}
	stored := h.store.load(h.token)
	if stored.Pending == nil || stored.ServingGeneration != 0 {
		t.Fatalf("stored claim = %+v, want the task kept and no run served", stored)
	}
	if resumes := h.wantCalls("Resume", 1); resumes[0].Spec.ResumeSessionFile != sessionFile {
		t.Fatalf("resumed %q, want the claim's own session %q", resumes[0].Spec.ResumeSessionFile, sessionFile)
	}

	h.relaunched()
	if resent := h.wantPrompts(2)[1]; resent.DeliveryID != sent {
		t.Fatalf("re-sent %+v, want the task under its id %s", resent, sent)
	}
	if h.store.load(h.token).Session != session {
		t.Fatalf("session after the backstop = %q, want the same session brought back", h.store.load(h.token).Session)
	}
}

func TestTheBackstopJudgesAClaimThatHasNotSteppedFromItsTurnsStart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.workingOnATask("implement the plan")
	started := h.clock.Now()
	if step := h.store.step(h.token); !step.TurnStartedAt.Equal(started) || !step.At.IsZero() {
		t.Fatalf("the record of a claim that has stepped none = %+v, want the turn's start alone", step)
	}
	h.advance(backstopBound + time.Minute)

	h.must(h.backstop(started))

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})

	bare := newHarness(t)
	bare.workingOnATask("implement the plan")
	bare.m.steppedAt = time.Time{}
	bare.m.claim.Step = StepRecord{}
	bare.advance(backstopBound + time.Minute)

	bare.must(bare.backstop(bare.clock.Now().Add(-backstopBound - time.Minute)))

	bare.wantState(StateWorking)
	bare.wantCalls("Resume", 0)
}

func TestTheBackstopLeavesAClaimWhoseRecordMovedInsideItsBound(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.workingOnATask("implement the plan")
	last := h.clock.Now()
	for range 4 {
		h.advance(backstopBound - time.Minute)
		h.stepped("bash", "toolu_turn1_0", toolArgs, false)
	}
	h.advance(time.Minute)

	h.must(h.backstop(last))

	h.wantState(StateWorking)
	h.wantCalls("Resume", 0)
	h.wantCalls("Suspend", 0)
	h.wantBudgets(Budgets{})
	if p := h.pending(); p.Interrupted {
		t.Fatalf("pending after a record that moved = %+v, want the turn untouched", p)
	}
}

func TestTheBackstopDoesNotWaitForATurnThatNeverEnds(t *testing.T) {
	t.Parallel()
	held := newHarness(t)
	held.workingOnATask("implement the plan")
	held.advance(backstopBound + time.Minute)
	if err := held.handle(RequestSuspend{Claim: held.token, By: SuspendedByDaemon, Reason: "the issue closed"}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("a suspension mid-turn = %v, want it held for the turn", err)
	}
	held.wantState(StateWorking)

	h := newHarness(t)
	started := h.clock.Now()
	h.workingOnATask("implement the plan")
	h.advance(backstopBound + time.Minute)
	request := h.backstop(started)
	if !request.Deadline.Before(h.clock.Now()) {
		t.Fatalf("the request's deadline is %s, want a moment already past at %s", request.Deadline, h.clock.Now())
	}

	h.must(request)

	h.wantState(StateLaunching)
	h.wantCalls("Resume", 1)
}

func TestTheBackstopChargesNothingAfterTheWorkersOwnTwoExits(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.workingOnATask("implement the plan")

	for exit := range 2 {
		h.observe(runtime.Gone)
		h.wantState(StateLaunching)
		if got := h.budgets().Deaths; got != exit+1 {
			t.Fatalf("deaths after exit %d = %d, want %d", exit+1, got, exit+1)
		}
		h.relaunched()
		h.must(StreamTurnStart{Claim: h.token})
		h.take()
	}
	before := h.budgets()
	last := h.clock.Now()
	h.advance(backstopBound + time.Minute)

	h.must(h.backstop(last))

	h.wantState(StateLaunching)
	if got := h.budgets(); got != before {
		t.Fatalf("budgets after the backstop = %+v, want them unchanged at %+v: the stop charges nothing", got, before)
	}
	if got := h.budgets().Deaths; got != 2 {
		t.Fatalf("deaths after the backstop = %d, want the worker's own two", got)
	}
	h.relaunched()
	h.wantState(StateReady)
}

func TestTheBackstopWithAHeldSuspensionSuspendsTheClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.workingOnATask("implement the plan")
	last := h.clock.Now()
	loc := h.locator()
	if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn = %v, want ErrSuspendHeld", err)
	}
	h.advance(backstopBound + time.Minute)

	h.must(h.backstop(last))

	h.wantState(StateSuspended)
	h.wantBudgets(Budgets{})
	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != loc {
		t.Fatalf("suspended %+v, want the stalled process %+v", suspend.Locator, loc)
	}
	h.wantCalls("Resume", 0)
}

func TestTheBackstopLeavesAClaimAlreadyQueuedForAWake(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	stepped := h.clock.Now().Add(-backstopBound - time.Minute)
	working := stalePluginClaim(wakeClaim(secondToken, StateWorking), h.deps.PluginContract)
	working.State = StateWorking
	working.Step = StepRecord{At: stepped, TurnStartedAt: stepped, Tool: "bash", CallID: "toolu_turn1_0", StartedAt: stepped}
	stalled := h.machineFor(working)
	backstop := StallBackstop{Claim: secondToken, Bound: backstopBound,
		Deadline: stepped.Add(backstopBound), Step: working.Step}

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(stalled, backstop)
	parked := stalled.View().WakeWaiting
	if parked == nil || parked.Kind != WakeLaunch {
		t.Fatalf("the claim holds wake %+v, want the backstop's launch waiting its turn", parked)
	}

	h.mustPostTo(stalled, backstop)

	if held := stalled.View().WakeWaiting; held == nil || *held != *parked {
		t.Fatalf("the claim holds wake %+v, want the one it held, %+v: the second post took no second token", held, parked)
	}
	if got := stalled.Claim().State; got != StateWorking {
		t.Fatalf("the claim is %s, want it left %s: its turn is the parked wake's to end", got, StateWorking)
	}
	h.wantStarts(secondToken, 0)
	if lines := h.logs.lines("supervise: the stall backstop found this claim already queued for a wake"); len(lines) != 1 {
		t.Fatalf("the backstop wrote %d lines about the wake it left the claim to, want 1", len(lines))
	}
}

func TestTheBackstopReportsOnlyTheEndItMade(t *testing.T) {
	t.Parallel()
	h, stops := backstopReports(t)
	h.workingOnATask("implement the plan")
	h.advance(time.Minute)
	h.stepped("bash", "toolu_turn1_0", toolArgs, false)
	last := h.clock.Now()
	swept := h.store.step(h.token)
	h.advance(backstopBound + time.Minute)

	h.must(h.backstop(last))

	h.wantState(StateLaunching)
	want := StallBackstopStop{Step: swept, LastStep: last, Bound: backstopBound, End: EndRelaunched}
	if len(*stops) != 1 || (*stops)[0] != want {
		t.Fatalf("the backstop reported %+v, want one end of the turn, %+v", *stops, want)
	}

	moved, movedStops := backstopReports(t)
	moved.workingOnATask("implement the plan")
	began := moved.clock.Now()
	moved.advance(backstopBound + time.Minute)
	moved.stepped("bash", "toolu_turn1_0", toolArgs, false)

	moved.must(moved.backstop(began))

	moved.wantState(StateWorking)
	if len(*movedStops) != 0 {
		t.Fatalf("the backstop reported %+v over a claim whose record moved, want nothing told", *movedStops)
	}
}

func TestTheBackstopReportsASuspendedEndAsSuspended(t *testing.T) {
	t.Parallel()
	h, stops := backstopReports(t)
	h.workingOnATask("implement the plan")
	if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn = %v, want ErrSuspendHeld", err)
	}
	loc := h.locator()

	last := h.clock.Now().Add(-backstopBound - time.Minute)
	stalled := StepRecord{At: last, TurnStartedAt: last, Tool: "bash", CallID: "toolu_turn1_0", StartedAt: last}
	h.m.steppedAt, h.m.claim.Step = last, stalled

	h.must(h.backstopOf(last, stalled))

	h.wantState(StateSuspended)
	h.wantCalls("Resume", 0)
	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != loc {
		t.Fatalf("suspended %+v, want the stalled process %+v", suspend.Locator, loc)
	}
	want := StallBackstopStop{Step: stalled, LastStep: last, Bound: backstopBound, End: EndSuspended}
	if len(*stops) != 1 || (*stops)[0] != want {
		t.Fatalf("the backstop reported %+v, want one end the held suspension made, %+v", *stops, want)
	}
}

func TestTheBackstopTellsTheOwnerOfAnEndWhoseLaunchWriteFailed(t *testing.T) {
	t.Parallel()
	h, stops := backstopReports(t)
	h.workingOnATask("implement the plan")
	h.advance(time.Minute)
	h.stepped("bash", "toolu_turn1_0", toolArgs, false)
	last := h.clock.Now()
	swept := h.store.step(h.token)
	h.advance(backstopBound + time.Minute)
	h.store.fail("PutClaim", errBoom)

	if err := h.handle(h.backstop(last)); !errors.Is(err, errBoom) {
		t.Fatalf("the backstop whose launch the store would not take = %v, want the store's refusal", err)
	}

	if c := h.claim(); c.State != StateLaunching || c.Locator != nil {
		t.Fatalf("the claim is %s with locator %+v, want it launching with the stalled process let go", c.State, c.Locator)
	}
	want := StallBackstopStop{Step: swept, LastStep: last, Bound: backstopBound, End: EndRelaunchPending}
	if len(*stops) != 1 || (*stops)[0] != want {
		t.Fatalf("the backstop reported %+v, want the one end it made told to the owner, %+v", *stops, want)
	}
}

func TestTheBackstopTellsTheOwnerOfARelaunchWhoseWriteFailed(t *testing.T) {
	t.Parallel()
	h, stops := backstopReports(t)
	h.workingOnATask("implement the plan")
	h.advance(time.Minute)
	h.stepped("bash", "toolu_turn1_0", toolArgs, false)
	last := h.clock.Now()
	swept := h.store.step(h.token)
	h.advance(backstopBound + time.Minute)
	h.m.deps.Runtime = &failingWriteAfterResume{Runtime: h.rt, store: h.store}

	if err := h.handle(h.backstop(last)); !errors.Is(err, errBoom) {
		t.Fatalf("the backstop whose started process could not be written = %v, want the store's refusal", err)
	}

	if c := h.claim(); c.State != StateLaunching || c.Locator == nil {
		t.Fatalf("the claim is %s with locator %+v, want it launching on the process the runtime started", c.State, c.Locator)
	}
	want := StallBackstopStop{Step: swept, LastStep: last, Bound: backstopBound, End: EndRelaunched}
	if len(*stops) != 1 || (*stops)[0] != want {
		t.Fatalf("the backstop reported %+v, want the one end it made told to the owner, %+v", *stops, want)
	}
}

type failingWriteAfterResume struct {
	*fake.Runtime
	store *memStore
}

func (r *failingWriteAfterResume) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := r.Runtime.Resume(ctx, prev, spec)
	r.store.fail("PutClaim", errBoom)
	return loc, err
}

func TestTheBackstopTellsTheOwnerOfAnEndThatFailedTheClaim(t *testing.T) {
	t.Parallel()
	h, stops := backstopReports(t)
	h.workingOnATask("implement the plan")
	h.advance(time.Minute)
	h.stepped("bash", "toolu_turn1_0", toolArgs, false)
	last := h.clock.Now()
	swept := h.store.step(h.token)
	h.advance(backstopBound + time.Minute)
	refused := errors.New("the pod did not start")
	for range testLimits().LaunchFailures {
		h.rt.ScriptResume(fake.SpawnResult{Err: refused})
	}

	if err := h.handle(h.backstop(last)); !errors.Is(err, refused) {
		t.Fatalf("the backstop whose every relaunch the runtime refused = %v, want the runtime's refusal", err)
	}
	h.wantState(StateFailed)

	want := StallBackstopStop{Step: swept, LastStep: last, Bound: backstopBound, End: EndFailed,
		LaunchFailures: testLimits().LaunchFailures}
	if len(*stops) != 1 || (*stops)[0] != want {
		t.Fatalf("the backstop reported %+v, want the one end it made told to the owner, %+v", *stops, want)
	}
}

func TestTheBackstopTellsNobodyOfAnEndTheStoreRefusedBeforeItWasMade(t *testing.T) {
	t.Parallel()
	h, stops := backstopReports(t)
	h.workingOnATask("implement the plan")
	h.advance(time.Minute)
	h.stepped("bash", "toolu_turn1_0", toolArgs, false)
	last := h.clock.Now()
	loc := h.locator()
	h.advance(backstopBound + time.Minute)
	h.store.fail("PutDelivery", errBoom)

	if err := h.handle(h.backstop(last)); !errors.Is(err, errBoom) {
		t.Fatalf("the backstop whose take-back the store would not take = %v, want the store's refusal", err)
	}

	c := h.claim()
	if c.State != StateWorking || c.Locator == nil || *c.Locator != loc {
		t.Fatalf("the claim is %s with locator %+v, want its turn left on the process %+v", c.State, c.Locator, loc)
	}
	h.wantCalls("Resume", 0)
	if len(*stops) != 0 {
		t.Fatalf("the backstop reported %+v over a turn it did not end, want nobody told", *stops)
	}
}

func TestTheBackstopTellsTheOwnerOfAReplacementThePacingParkedOnce(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	var stops []StallBackstopStop
	h.deps.StallBackstopped = func(_ Claim, stop StallBackstopStop) { stops = append(stops, stop) }
	stepped := h.clock.Now().Add(-backstopBound - time.Minute)
	working := stalePluginClaim(wakeClaim(secondToken, StateWorking), h.deps.PluginContract)
	working.State = StateWorking
	working.Step = StepRecord{At: stepped, TurnStartedAt: stepped, Tool: "bash", CallID: "toolu_turn1_0", StartedAt: stepped}
	working.Pending = &Delivery{ID: "outbox:7", Task: "implement the plan", QueuedAt: stepped,
		DeliveredAt: stepped, ConfirmedAt: stepped}
	stalled := h.machineFor(working)

	h.must(RequestSpawn{Claim: h.token})

	h.mustPostTo(stalled, StallBackstop{Claim: secondToken, Bound: backstopBound,
		Deadline: stepped.Add(backstopBound), Step: working.Step})

	parked := stalled.View().WakeWaiting
	if parked == nil || parked.Kind != WakeLaunch {
		t.Fatalf("the claim holds wake %+v, want the backstop's launch waiting its turn", parked)
	}
	if c := stalled.Claim(); c.State != StateWorking || c.Locator == nil {
		t.Fatalf("the claim is %s with locator %+v, want it left in its turn until the wake's turn comes", c.State, c.Locator)
	}
	if c := stalled.Claim(); c.Pending == nil || !c.Pending.Interrupted || !c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the claim's task after the park = %+v, want it taken back and owed: this is what the owner is told of", c.Pending)
	}
	h.wantStarts(secondToken, 0)
	want := StallBackstopStop{Step: working.Step, LastStep: stepped, Bound: backstopBound, End: EndRelaunchParked, WakeDue: parked.At}
	if len(stops) != 1 || stops[0] != want {
		t.Fatalf("the backstop reported %+v over a replacement the pacing parked, want the one end it made, %+v", stops, want)
	}

	h.clock.Advance(wakeInterval + wakePart)
	testwait.Returns(t, "the stalled claim's machine's decisions in flight to end", stalled.Wait)

	h.wantStarts(secondToken, 1)
	if c := stalled.Claim(); c.State != StateLaunching {
		t.Fatalf("the claim is %s after the wake's turn, want it launching on the replacement that turn made", c.State)
	}
	if len(stops) != 1 {
		t.Fatalf("the backstop reported %+v, want the one notice: the wake's turn carries out the end already told", stops)
	}
}

func podBackstopReports(t *testing.T) (*harness, *[]StallBackstopStop, time.Time, StepRecord, *podRole) {
	t.Helper()
	h := podHarness(t, "")
	stops := &[]StallBackstopStop{}
	h.deps.StallBackstopped = func(_ Claim, stop StallBackstopStop) { *stops = append(*stops, stop) }
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	last, swept := stalledSweep(h)
	loading := h.podRole(claim.RoleArchitect, StateSuspended)
	h.mustPostTo(loading.m, RequestResume{Claim: loading.token, By: SuspendedByOperator})
	h.wantStarts(loading.token, 1)
	return h, stops, last, swept, loading
}

func TestTheBackstopTellsTheOwnerOfAReplacementWaitingForItsIssuePod(t *testing.T) {
	t.Parallel()
	h, stops, last, swept, loading := podBackstopReports(t)
	stalledLoc := h.locator()

	h.must(h.backstop(last))

	want := StallBackstopStop{Step: swept, LastStep: last, Bound: backstopBound, End: EndRelaunchWaitsForPod}
	if len(*stops) != 1 || (*stops)[0] != want {
		t.Fatalf("the backstop reported %+v over a replacement waiting at its pod's gate, want the one end it made, %+v", *stops, want)
	}
	if c := h.claim(); c.State != StateLaunching || c.Locator != nil {
		t.Fatalf("the claim is %s with locator %+v, want it launching with no process while its replacement waits at the gate", c.State, c.Locator)
	}
	if p := h.pending(); !p.Interrupted || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the claim's task after the backstop = %+v, want it taken back and owed", p)
	}
	if waiting := h.podWaiting(); !slices.Equal(waiting, []claim.Token{h.token}) {
		t.Fatalf("starts waiting for the pod = %v, want the replacement's alone", waiting)
	}
	h.wantStarts(h.token, 1)
	if stopped := h.wantCalls("Suspend", 1)[0]; stopped.Locator != stalledLoc {
		t.Fatalf("stopped %+v, want the stalled process %+v, stopped where the replacement parked", stopped.Locator, stalledLoc)
	}

	h.loadEnds(loading)
	h.wantGrantedStart(&podRole{token: h.token, m: h.m}, 2)
	if resumed := h.calls("Resume"); len(resumed) == 0 || resumed[len(resumed)-1].Spec.Claim != h.token {
		t.Fatalf("the replacement's start was no resume of the claim's session: %v", h.rt.Methods())
	}
	if len(*stops) != 1 {
		t.Fatalf("the backstop reported %+v, want the one notice", *stops)
	}
}

func TestTheBackstopTellsTheOwnerOfASuspendedEndWhoseWriteFailed(t *testing.T) {
	t.Parallel()
	h, stops := backstopReports(t)
	h.workingOnATask("implement the plan")
	if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn = %v, want ErrSuspendHeld", err)
	}
	loc := h.locator()
	last := h.clock.Now().Add(-backstopBound - time.Minute)
	stalled := StepRecord{At: last, TurnStartedAt: last, Tool: "bash", CallID: "toolu_turn1_0", StartedAt: last}
	h.m.steppedAt, h.m.claim.Step = last, stalled
	h.store.fail("PutClaim", errBoom)

	if err := h.handle(h.backstopOf(last, stalled)); !errors.Is(err, errBoom) {
		t.Fatalf("the backstop whose suspension the store would not write = %v, want the store's refusal", err)
	}

	h.wantState(StateSuspended)
	h.wantCalls("Resume", 0)
	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != loc {
		t.Fatalf("suspended %+v, want the stalled process %+v", suspend.Locator, loc)
	}
	want := StallBackstopStop{Step: stalled, LastStep: last, Bound: backstopBound, End: EndSuspended}
	if len(*stops) != 1 || (*stops)[0] != want {
		t.Fatalf("the backstop reported %+v, want the one end it made told to the owner, %+v", *stops, want)
	}
}

func stalledFor(h *harness) time.Time {
	h.t.Helper()
	last, _ := stalledSweep(h)
	return last
}

func stalledSweep(h *harness) (time.Time, StepRecord) {
	h.t.Helper()
	h.workingOnATask("implement the plan")
	h.advance(time.Minute)
	h.stepped("bash", "toolu_turn1_0", toolArgs, false)
	last := h.clock.Now()
	swept := h.store.step(h.token)
	h.advance(backstopBound + time.Minute)
	return last, swept
}

func TestTheBackstopReportsAStopTheRuntimeRefusedWithTheLaunchWrite(t *testing.T) {
	t.Parallel()
	h, stops := backstopReports(t)
	last, swept := stalledSweep(h)
	h.rt.FailSuspend(errors.New("the pod would not stop"))
	h.store.fail("PutClaim", errBoom)

	if err := h.handle(h.backstop(last)); !errors.Is(err, errBoom) {
		t.Fatalf("the backstop whose launch the store would not take = %v, want the store's refusal", err)
	}

	if c := h.claim(); c.State != StateLaunching || c.Locator != nil {
		t.Fatalf("the claim is %s with locator %+v, want it launching with the stalled process let go", c.State, c.Locator)
	}
	want := StallBackstopStop{Step: swept, LastStep: last, Bound: backstopBound, End: EndRelaunchPending, StopUnconfirmed: true}
	if len(*stops) != 1 || (*stops)[0] != want {
		t.Fatalf("the backstop reported %+v, want the end it made with the stop left unconfirmed, %+v", *stops, want)
	}
}

func TestTheBackstopReportsNoUnconfirmedStopOnceTheReplacementStarted(t *testing.T) {
	t.Parallel()
	h, stops := backstopReports(t)
	last, swept := stalledSweep(h)
	h.rt.FailSuspend(errors.New("the pod would not stop"))
	h.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")})

	h.must(h.backstop(last))

	h.wantState(StateLaunching)
	if c := h.claim(); c.Locator == nil {
		t.Fatalf("the claim is %+v, want it recording the process the second try started", c)
	}
	want := StallBackstopStop{Step: swept, LastStep: last, Bound: backstopBound, End: EndRelaunched, LaunchFailures: 1}
	if len(*stops) != 1 || (*stops)[0] != want {
		t.Fatalf("the backstop reported %+v, want the relaunch it made with nothing left unstopped, %+v", *stops, want)
	}
}

func TestTheBackstopReportsNoUnconfirmedStopOnceALaterStopWasMade(t *testing.T) {
	t.Parallel()
	h, stops := backstopReports(t)
	last, swept := stalledSweep(h)
	refused := errors.New("the pod did not start")
	for range testLimits().LaunchFailures {
		h.rt.ScriptResume(fake.SpawnResult{Err: refused})
	}
	rt := &refusingTheFirstStop{Runtime: h.rt, refusal: errors.New("the pod would not stop")}
	h.m.deps.Runtime = rt

	if err := h.handle(h.backstop(last)); !errors.Is(err, refused) {
		t.Fatalf("the backstop whose every relaunch the runtime refused = %v, want the runtime's refusal", err)
	}

	h.wantState(StateFailed)
	if asked := []error{rt.refusal, nil, nil, nil}; !slices.Equal(rt.answers, asked) {
		t.Fatalf("the runtime answered the stops of the process this replacement let go with %v, want %v: the case is one stop refused and the later ones made", rt.answers, asked)
	}
	want := StallBackstopStop{Step: swept, LastStep: last, Bound: backstopBound, End: EndFailed,
		LaunchFailures: testLimits().LaunchFailures}
	if len(*stops) != 1 || (*stops)[0] != want {
		t.Fatalf("the backstop reported %+v, want the end it made with the stop a later try did make, %+v", *stops, want)
	}
}

type refusingTheFirstStop struct {
	*fake.Runtime
	refusal error
	answers []error
}

func (r *refusingTheFirstStop) Suspend(ctx context.Context, loc runtime.Locator) error {
	err := r.Runtime.Suspend(ctx, loc)
	if err == nil && len(r.answers) == 0 {
		err = r.refusal
	}
	r.answers = append(r.answers, err)
	return err
}

func TestTheBackstopReportsTheFailuresThisReplacementCharged(t *testing.T) {
	t.Parallel()
	h, stops := backstopReports(t)
	last, swept := stalledSweep(h)
	h.m.claim.Budgets.LaunchFailures = 1

	h.must(h.backstop(last))

	h.wantState(StateLaunching)
	if got := h.budgets().LaunchFailures; got != 1 {
		t.Fatalf("the claim's launch failures after the backstop = %d, want the one it came with: the stall charges nothing", got)
	}
	want := StallBackstopStop{Step: swept, LastStep: last, Bound: backstopBound, End: EndRelaunched}
	if len(*stops) != 1 || (*stops)[0] != want {
		t.Fatalf("the backstop reported %+v, want the relaunch it made with nothing of its own charged, %+v", *stops, want)
	}
}

func TestTheBackstopReportsAnUnconfirmedStopWhenItsOwnStopCutTheLaunchShort(t *testing.T) {
	t.Parallel()
	h, stops := backstopReports(t)
	last, swept := stalledSweep(h)
	h.m.deps.Runtime = &cancelInsideStop{Runtime: h.rt, cancel: h.cancel}

	if err := h.handle(h.backstop(last)); !errors.Is(err, context.Canceled) {
		t.Fatalf("the backstop whose launch the daemon's own stop cut short = %v, want the context's end", err)
	}

	if c := h.claim(); c.State != StateLaunching || c.Locator != nil {
		t.Fatalf("the claim is %s with locator %+v, want it launching with nothing started", c.State, c.Locator)
	}
	want := StallBackstopStop{Step: swept, LastStep: last, Bound: backstopBound, End: EndRelaunchPending, StopUnconfirmed: true}
	if len(*stops) != 1 || (*stops)[0] != want {
		t.Fatalf("the backstop reported %+v, want the end it made with its stop cut short before it was made, %+v", *stops, want)
	}
}

type cancelInsideStop struct {
	*fake.Runtime
	cancel context.CancelFunc
}

func (r *cancelInsideStop) Suspend(ctx context.Context, _ runtime.Locator) error {
	r.cancel()
	return ctx.Err()
}

func (r *cancelInsideStop) Resume(ctx context.Context, _ *runtime.Locator, _ runtime.SpawnSpec) (runtime.Locator, error) {
	return runtime.Locator{}, ctx.Err()
}

func TestTheBackstopReportsAStopTheRuntimeMadeAfterAnEarlierRefusal(t *testing.T) {
	t.Parallel()
	h, stops := backstopReports(t)
	last, swept := stalledSweep(h)
	h.m.stopUnconfirmed = true
	h.store.fail("PutClaim", errBoom)

	if err := h.handle(h.backstop(last)); !errors.Is(err, errBoom) {
		t.Fatalf("the backstop whose launch the store would not take = %v, want the store's refusal", err)
	}

	want := StallBackstopStop{Step: swept, LastStep: last, Bound: backstopBound, End: EndRelaunchPending}
	if len(*stops) != 1 || (*stops)[0] != want {
		t.Fatalf("the backstop reported %+v, want the end it made with the stop this replacement did make, %+v", *stops, want)
	}
}

func TestTheStallRecoveriesLogAClaimThatRecordsNoProcess(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, line string
		act        func(h *harness, m *Machine) error
	}{
		{
			name: "the backstop's own end of the stalled turn",
			line: "the daemon's stall backstop ends a turn whose agent stopped stepping",
			act: func(h *harness, m *Machine) error {
				c := m.Claim()
				return h.postTo(m, StallBackstop{Claim: c.Token, Bound: backstopBound,
					Deadline: c.Step.LastStep().Add(backstopBound), Step: c.Step})
			},
		},
		{
			name: "the replacement of a process at a stale address",
			line: "the process is alive at a stale address",
			act: func(h *harness, m *Machine) error {
				return h.insideDecision(m, func() error {
					return m.repoint(h.ctx, runtime.Observation{Kind: runtime.StaleAddress,
						At: h.clock.Now(), Detail: "the worker stream moved"})
				})
			},
		},
		{
			name: "the replacement of a process the daemon displaced",
			line: "the process was displaced through no fault of its own",
			act: func(h *harness, m *Machine) error {
				return h.insideDecision(m, func() error {
					return m.displaced(h.ctx, runtime.Observation{Kind: runtime.Gone, Displaced: true,
						At: h.clock.Now(), Detail: "the daemon replaced the pod"})
				})
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			stepped := h.clock.Now().Add(-backstopBound - time.Minute)
			working := queuedClaim()
			working.State, working.Locator = StateWorking, nil
			working.Step = StepRecord{At: stepped, TurnStartedAt: stepped, Tool: "bash",
				CallID: "toolu_turn1_0", StartedAt: stepped}
			m := h.machineFor(working)

			if err := tc.act(h, m); err != nil {
				t.Fatalf("the recovery over a claim that records no process = %v, want it to run", err)
			}

			if lines := h.logs.lines(tc.line, noProcessRecorded); len(lines) != 1 {
				t.Fatalf("the lines of this recovery naming the claim's process = %v, want the one saying %q", lines, noProcessRecorded)
			}
		})
	}
}

func (h *harness) insideDecision(m *Machine, step func() error) error {
	h.t.Helper()
	m.mu.Lock()
	defer m.unlock()
	m.section = "insideDecision"
	return step()
}
