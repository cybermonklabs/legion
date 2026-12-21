package supervise

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A provider error's take-back whose write the store does not take, where the store goes on taking
// every write of the claim alone, survives a restart. The result clears the task's confirmation in
// memory, the store owes that write (WriteOwed), and the turn's end then writes the claim. That
// write carries the take-back (carryPending), so it fails with it, and the store keeps the claim
// and the task as they stood before the take-back. After the restart the Uncertain report retires
// nothing and the claim's deaths are what the store held.
// The restored rows are those from before the take-back, as a crash between a decision and its
// write leaves them, so this row does not drive the turn's end the restored daemon asks about.
//
// The negative control is the obligation not set: the turn's end writes the claim alone, idle
// with deaths reset, beside the task still confirmed. The Uncertain report then retires the
// task as served.
func TestAProviderErrorsTakeBackTheStoreRefusedSurvivesARestart(t *testing.T) {
	t.Parallel()
	if got := writeFailureOf(errBoom); got != WriteOwed {
		t.Fatalf("writeFailureOf(errBoom) = %v, want WriteOwed", got)
	}
	h, before := workingClaimBeforeTakeBack(t)
	failProviderTakeBack(h)

	stored := h.store.load(h.token)
	if !reflect.DeepEqual(stored, before) {
		t.Errorf("claim-alone write before restart: stored state %s, want the unchanged %s claim and delivery", stored.State, before.State)
	}
	h.store.fail("PutDelivery", nil)
	h.restart()
	h.observe(runtime.Uncertain)

	got := h.claim()
	if got.Pending == nil || got.Pending.Task != before.Pending.Task {
		t.Errorf("lost task %q after restart and Uncertain: pending = %+v, delivery log = %v",
			before.Pending.Task, got.Pending, h.store.deliveryLog())
	}
	wantNoTakeBackRetirement(h)
	if got.Budgets.Deaths != stored.Budgets.Deaths {
		t.Errorf("deaths after restart = %d, want the stored count %d", got.Budgets.Deaths, stored.Budgets.Deaths)
	}
}

// The take-back holds while the daemon runs when its write fails owed: the turn's end retires
// nothing, the task stays pending and unconfirmed, and it is sent again. The failed result returns
// before it arms the provider-error ladder, so the sweep's Alive report sends the task once the
// store takes writes again; a second provider error, its take-back written, then shows the ladder
// sending the task at its first step.
//
// The negative control is a take-back written before memory moves: the failed write would leave
// the task confirmed, and the turn's end would retire it as served.
func TestAProviderErrorsTakeBackHoldsWithoutARestart(t *testing.T) {
	t.Parallel()
	h, before := workingClaimBeforeTakeBack(t)
	sent := len(h.prompts())
	failProviderTakeBack(h)
	h.wantState(StateIdle)
	wantTakeBackPending(h, before.Pending.Task)
	wantNoTakeBackRetirement(h)

	h.store.fail("PutDelivery", nil)
	h.advance(testProbe)
	h.observe(runtime.Alive)
	if message := h.wantPrompts(sent + 1)[sent].Message; !strings.HasSuffix(message, before.Pending.Task) {
		t.Fatalf("retry sent %q, want the task %q again", message, before.Pending.Task)
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.errorTurn(StreamPromptResult{Error: "overloaded_error", HTTPStatus: 529})
	if message := h.climbs(sent+1, 30*time.Second); !strings.HasSuffix(message, before.Pending.Task) {
		t.Fatalf("the ladder sent %q, want the task %q again", message, before.Pending.Task)
	}
	wantNoTakeBackRetirement(h)
}

// While every write that carries the take-back fails owed, no write stores the claim without it:
// the turn's end and the next decision's repair of that owed write each fail, memory moves on
// (idle, the task unconfirmed), and the store keeps the claim and the task as they stood before
// the take-back.
//
// The negative control is the obligation not set: the store's history records the claim written
// alone, idle, beside the task still confirmed.
func TestNoClaimWriteLeavesAnOwedTakeBackBehind(t *testing.T) {
	t.Parallel()
	h, before := workingClaimBeforeTakeBack(t)
	writes := len(h.store.history())
	failProviderTakeBack(h)
	err := h.handle(RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), Kind: runtime.Uncertain, At: h.clock.Now(),
	}})

	if extra := h.store.history()[writes:]; len(extra) != 0 {
		t.Errorf("%d claim-alone writes landed while the take-back was owed (last state %s)", len(extra), extra[len(extra)-1].State)
	}
	if stored := h.store.load(h.token); !reflect.DeepEqual(stored, before) {
		t.Errorf("stored state %s, want the unchanged %s claim and delivery", stored.State, before.State)
	}
	if !errors.Is(err, errBoom) {
		t.Errorf("Uncertain returned %v, want its write to fail with %v", err, errBoom)
	}
	h.wantState(StateIdle)
	wantTakeBackPending(h, before.Pending.Task)
}

// Once the write that carries the take-back lands, the store holds what memory holds and nothing is
// owed, and the next restart reads the task as taken back: unconfirmed, sent again at the sweep's
// Alive report, not retired, the deaths unchanged.
//
// The negative control is a write that lands without the take-back: the restored claim would read
// the task as confirmed beside a turn that is over and retire it instead of sending it.
func TestAWrittenTakeBackSurvivesARestart(t *testing.T) {
	t.Parallel()
	h, before := workingClaimBeforeTakeBack(t)
	failProviderTakeBack(h)
	deliveryWrites := len(h.store.deliveryLog())

	h.store.fail("PutDelivery", nil)
	h.observe(runtime.Uncertain)
	h.wantState(StateIdle)
	wantTakeBackPending(h, before.Pending.Task)
	stored := h.store.load(h.token)
	memory := h.claim()
	// PutClaimStep owns Step. The claim write leaves that column as it was. A delivery's ShimRecord
	// is written from the machine's copy of the shim's record at each write (Machine.shimRecord)
	// and is never held on memory's pending delivery, so it too is the store's alone.
	memory.Step = stored.Step
	if memory.Pending != nil && stored.Pending != nil {
		memory.Pending.ShimRecord = stored.Pending.ShimRecord
	}
	if !reflect.DeepEqual(StoredClaim(stored), StoredClaim(memory)) || !reflect.DeepEqual(stored.Pending, memory.Pending) {
		t.Fatalf("stored claim or delivery differs from memory after writes recover: state = %s, delivery = %+v", stored.State, stored.Pending)
	}
	h.m.mu.Lock()
	owed := h.m.owedWrite != nil || h.m.unsaved || h.m.carriesPending()
	h.m.mu.Unlock()
	if owed {
		t.Fatal("the write landed but the take-back is still owed")
	}
	log := h.store.deliveryLog()
	if len(log) == deliveryWrites || log[len(log)-1] != "put "+stored.Pending.ID {
		t.Fatalf("delivery log = %v, want a new write of the take-back %s", log, stored.Pending.ID)
	}

	sent := len(h.prompts())
	h.restart()
	h.wantState(StateIdle)
	wantTakeBackPending(h, before.Pending.Task)
	h.observe(runtime.Alive)
	if message := h.wantPrompts(sent + 1)[sent].Message; !strings.HasSuffix(message, before.Pending.Task) {
		t.Fatalf("after restart the daemon sent %q, want the task %q again", message, before.Pending.Task)
	}
	wantNoTakeBackRetirement(h)
	if deaths := h.claim().Budgets.Deaths; deaths != stored.Budgets.Deaths {
		t.Fatalf("deaths after restart and Alive = %d, want the stored count %d", deaths, stored.Budgets.Deaths)
	}
}

// A busy refusal's take-back of a confirmation (refused) whose write the store does not take, where
// the store goes on taking every write of the claim alone, survives a restart, as a provider
// error's take-back does: refused is a caller of takeBackConfirmation that clears a confirmation
// in memory before its write lands. The claim has one counted death. The notice's turn confirms
// the task while its send is in flight, the busy answer takes that confirmation back in memory,
// the store owes the write (WriteOwed), and the notice's turn then ends. A claim write that landed
// alone there would store the claim idle beside the task still confirmed, which the Uncertain
// report after a restart retires as served, uncounting the death; with the take-back carried, the
// task stays pending and the death stays counted.
func TestABusyRefusalsTakeBackTheStoreRefusedSurvivesARestart(t *testing.T) {
	t.Parallel()
	h := workingClaim(t)
	task := h.pending().Task
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)
	gated := newGatedConn()
	h.conns.Register(h.token, gated)
	h.must(StreamHello{Claim: h.token, Generation: h.generation()})
	h.register()
	if err := h.m.Handle(h.ctx, RequestReady{Claim: h.token, Generation: h.generation(), Session: session}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the re-send", gated.entered)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
		t.Fatal(err)
	}
	if before := h.store.load(h.token); before.State != StateWorking || before.Pending == nil || before.Pending.ConfirmedAt.IsZero() || before.Budgets.Deaths != 1 {
		t.Fatalf("before the refusal, store has state %s, pending %+v and deaths %d, want working with a confirmed task and one death",
			before.State, before.Pending, before.Budgets.Deaths)
	}
	h.store.fail("PutDelivery", errBoom)
	gated.FailPrompt(busyRefusal())
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	wantTakeBackPending(h, task)
	// No connection takes the send the turn's end makes, so the task waits for the next one.
	h.conns.Remove(h.token)
	if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil && !errors.Is(err, errBoom) {
		t.Fatalf("turn end returned %v, want nil or %v", err, errBoom)
	}

	if stored := h.store.load(h.token); stored.State == StateIdle && stored.Pending != nil && !stored.Pending.ConfirmedAt.IsZero() {
		t.Errorf("claim-alone write before restart: store has the claim idle beside the task still confirmed, which a restart retires as served")
	}
	h.store.fail("PutDelivery", nil)
	h.restart()
	h.observe(runtime.Uncertain)
	got := h.claim()
	if got.Pending == nil || got.Pending.Task != task {
		t.Errorf("lost task %q after restart and Uncertain: pending = %+v, delivery log = %v", task, got.Pending, h.store.deliveryLog())
	}
	wantNoTakeBackRetirement(h)
	if got.Budgets.Deaths != 1 {
		t.Errorf("deaths after restart and Uncertain = %d, want 1", got.Budgets.Deaths)
	}
}

// A refused adoption finds the task unconfirmed. When its delivery write fails owed, the
// operator's suspension can still write the claim alone and leave the task pending. There is no
// confirmation in the store to take back. The negative control sets the carry anyway: the
// suspension's write then carries the delivery and fails, leaving the stored claim ready.
func TestARefusalsTakeBackOfAnUnconfirmedTaskCarriesNothing(t *testing.T) {
	t.Parallel()
	h := adoptingHarness(t)
	h.rt.FailAdoptWorkingCopy(adoptRefusal(staleLockRefusal))
	const task = "the task"
	h.must(RequestDeliver{Claim: h.token, Task: task, Phase: phase.Implementing})
	wantTakeBackPending(h, task)

	// Block only the delivery writes, after the queue's own write lands.
	h.store.fail("PutDelivery", errBoom)
	h.observe(runtime.Alive)
	if p := h.pending(); p.SendFailures != 2 || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the re-send, pending = %+v, want two refused sends and no confirmation", p)
	}
	if p := h.store.load(h.token).Pending; p == nil || p.SendFailures != 1 {
		t.Fatalf("after the re-send, stored pending = %+v, want only the first refusal recorded", p)
	}
	wantSuspensionWritesTheClaimAlone(h, task)
}

// A late refusal of an acknowledged prompt that started no turn is takeBackPending's take-back of a
// task no turn confirmed, the other caller's half of the row above. When its delivery write fails
// owed, the operator's suspension still writes the claim alone and leaves the task pending. The
// negative control sets the carry anyway: the suspension's write then carries the delivery and
// fails, leaving the stored claim ready.
func TestALateRefusalsTakeBackOfAnUnconfirmedTaskCarriesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	const task = "the task"
	h.must(RequestDeliver{Claim: h.token, Task: task})
	refused := h.wantPrompts(1)[0].DeliveryID
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending = %+v, want the acknowledged task unconfirmed", p)
	}

	h.store.fail("PutDelivery", errBoom)
	if err := h.handle(StreamLateRefusal{Claim: h.token, DeliveryID: refused, Error: "No API key found for anthropic"}); !errors.Is(err, errBoom) {
		t.Fatalf("late refusal returned %v, want its take-back's write to fail with %v", err, errBoom)
	}
	wantTakeBackPending(h, task)
	wantSuspensionWritesTheClaimAlone(h, task)
}

// workingClaimBeforeTakeBack returns the working claim after one death and a relaunch. Its
// second turn has confirmed the task, and the store still counts the death against that task.
func workingClaimBeforeTakeBack(t *testing.T) (*harness, Claim) {
	t.Helper()
	h := workingClaim(t)
	h.observe(runtime.Gone)
	h.relaunched()
	h.must(StreamTurnStart{Claim: h.token})
	h.wantBudgets(Budgets{Deaths: 1})
	before := h.store.load(h.token)
	if before.State != StateWorking || before.Pending == nil || before.Pending.ConfirmedAt.IsZero() || before.Budgets.Deaths != 1 {
		t.Fatalf("before the take-back, store has state %s, pending %+v and deaths %d, want working with a confirmed task and one death",
			before.State, before.Pending, before.Budgets.Deaths)
	}
	return h, before
}

// failProviderTakeBack answers the pending prompt with a provider error, then ends its turn with
// no second result, as errorTurn does in the other order. Its store failure blocks every write
// with a delivery but leaves a claim-alone write free to land.
func failProviderTakeBack(h *harness) {
	h.t.Helper()
	h.store.fail("PutDelivery", errBoom)
	if err := h.handle(StreamPromptResult{
		Claim: h.token, DeliveryID: h.pending().ID, AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529,
	}); !errors.Is(err, errBoom) {
		h.t.Fatalf("provider-error result returned %v, want %v", err, errBoom)
	}
	if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil && !errors.Is(err, errBoom) {
		h.t.Fatalf("turn end returned %v, want nil or %v", err, errBoom)
	}
}

// wantTakeBackPending is memory holding task pending and unconfirmed: taken back, not retired.
func wantTakeBackPending(h *harness, task string) {
	h.t.Helper()
	if p := h.pending(); p.Task != task || !p.ConfirmedAt.IsZero() {
		h.t.Fatalf("pending = %+v, want task %q pending and unconfirmed", p, task)
	}
}

// wantSuspensionWritesTheClaimAlone is the operator's suspension written with the claim alone: the
// store holds the claim suspended beside the task still pending and unconfirmed, and no carry
// stands.
func wantSuspensionWritesTheClaimAlone(h *harness, task string) {
	h.t.Helper()
	err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	stored := h.store.load(h.token)
	if stored.State != StateSuspended || err != nil {
		h.t.Errorf("suspension returned %v and stored state %s, want nil and %s", err, stored.State, StateSuspended)
	}
	h.m.mu.Lock()
	carry := h.m.carriesPending()
	h.m.mu.Unlock()
	if carry {
		h.t.Error("the claim still carries a delivery that was never confirmed")
	}
	if stored.Pending == nil || stored.Pending.Task != task || !stored.Pending.ConfirmedAt.IsZero() {
		h.t.Errorf("stored pending = %+v, want task %q pending and unconfirmed", stored.Pending, task)
	}
	wantTakeBackPending(h, task)
}

// wantNoTakeBackRetirement is a delivery log with no retirement: no task was retired as served.
func wantNoTakeBackRetirement(h *harness) {
	h.t.Helper()
	for _, write := range h.store.deliveryLog() {
		if strings.HasPrefix(write, "retire ") {
			h.t.Errorf("the store retired a delivery: %s", write)
		}
	}
}
