package supervise

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// every write of the claim alone, survives a restart. The end of the turn that took the task, its
// last answer stopped on the provider's failure, clears the task's confirmation in memory, the
// store owes that write (WriteOwed), and the turn's end then writes the claim. That write carries
// the take-back (carryPending), so it fails with it, and the store keeps the claim and the task as
// they stood before the take-back. After the restart the Uncertain report retires nothing and the
// claim's deaths are what the store held.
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

// nothing, the claim goes idle with the task pending and untaken, and the sweep's Alive report
// publishes the task once the store takes writes again, as a message of its own the agent can
// take. The failed write leaves the attempt counted in memory, so the next provider error waits
// for the second step of the ladder.
func TestAProviderErrorsTakeBackHoldsWithoutARestart(t *testing.T) {
	t.Parallel()
	h, before := workingClaimBeforeTakeBack(t)
	sent := len(h.prompts())
	failProviderTakeBack(h)
	h.wantState(StateIdle)
	wantTakeBackPending(h, before.Pending.Task)
	if p := h.pending(); p.ProviderErrorRetries != 1 {
		t.Fatalf("provider-error retries after the failed write = %d, want the first attempt counted", p.ProviderErrorRetries)
	}
	wantNoTakeBackRetirement(h)

	h.store.fail("PutDelivery", nil)
	h.advance(testProbe)
	h.observe(runtime.Alive)
	wantPublishedAgainOfItsOwn(h, sent, before.Pending)
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.errorTurn(RequestTurnOutcome{Message: "529 overloaded_error", HTTPStatus: 529})
	if message := h.climbs(sent+1, time.Minute); !strings.HasSuffix(message, before.Pending.Task) {
		t.Fatalf("the ladder published %q, want the task %q again", message, before.Pending.Task)
	}
	wantNoTakeBackRetirement(h)
}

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

// owed, and the next restart reads the task as taken back: untaken, published again at the sweep's
// Alive report as a message of its own, not retired, the deaths unchanged.
// the task as confirmed beside a turn that is over and retire it instead of publishing it.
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
	// PutClaimStep owns Step. The claim write leaves that column as it was.
	memory.Step = stored.Step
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
	wantPublishedAgainOfItsOwn(h, sent, before.Pending)
	wantNoTakeBackRetirement(h)
	if deaths := h.claim().Budgets.Deaths; deaths != stored.Budgets.Deaths {
		t.Fatalf("deaths after restart and Alive = %d, want the stored count %d", deaths, stored.Budgets.Deaths)
	}
}

// A failed publish never confirms the task. A subsequent refused delivery write must not make
// operator suspension carry an unconfirmed delivery into its claim write.
func TestAFailedPublishOfAnUnconfirmedTaskDoesNotCarryTheDelivery(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	failPublishes(h, errBoom)
	const task = "the task"
	h.must(RequestDeliver{Claim: h.token, Task: task, Phase: phase.Implementing})
	wantTakeBackPending(h, task)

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

// second turn has taken the task, and the store still counts the death against that task.
func workingClaimBeforeTakeBack(t *testing.T) (*harness, Claim) {
	t.Helper()
	h := workingClaim(t)
	h.observe(runtime.Gone)
	h.relaunched()
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.wantBudgets(Budgets{Deaths: 1})
	before := h.store.load(h.token)
	if before.State != StateWorking || before.Pending == nil || before.Pending.ConfirmedAt.IsZero() || before.Budgets.Deaths != 1 {
		t.Fatalf("before the take-back, store has state %s, pending %+v and deaths %d, want working with a taken task and one death",
			before.State, before.Pending, before.Budgets.Deaths)
	}
	return h, before
}

// failProviderTakeBack ends the turn that took the pending task on the provider's failure: its
// last answer stopped on "error" (StreamAnswered.StopReason), so the turn's end takes the task
// back. Its store failure blocks every write with a delivery but leaves a claim-alone write free
// to land, and the take-back's write is the one it fails.
func failProviderTakeBack(h *harness) {
	h.t.Helper()
	h.store.fail("PutDelivery", errBoom)
	h.must(StreamAnswered{Claim: h.token, Model: "anthropic/claude", StopReason: stopReasonError, Generation: h.generation()})
	if err := h.handle(StreamTurnEnd{Claim: h.token}); !errors.Is(err, errBoom) {
		h.t.Fatalf("turn end returned %v, want its take-back's write to fail with %v", err, errBoom)
	}
}

// wantPublishedAgainOfItsOwn is one publish of task after the first sent, under a key other than
// the one its taken message went under, which stored a message of its own: the session that took
// the earlier message holds it, so a repeat of it would reach nobody.
func wantPublishedAgainOfItsOwn(h *harness, sent int, task *Delivery) {
	h.t.Helper()
	published := h.tasks.all()
	if len(published) != sent+1 {
		h.t.Fatalf("published %+v, want the task once more after the first %d", published, sent)
	}
	again, taken := published[sent], published[sent-1]
	if again.Payload["delivery_id"] != task.ID || !strings.HasSuffix(again.Message, task.Task) {
		h.t.Fatalf("published %+v, want the task %s (%q) again", again, task.ID, task.Task)
	}
	if again.DedupeKey == taken.DedupeKey || again.EventID == "" {
		h.t.Fatalf("published %+v under key %q after the taken message's %q, want a key of its own that stored a message",
			again, again.DedupeKey, taken.DedupeKey)
	}
}

func wantTakeBackPending(h *harness, task string) {
	h.t.Helper()
	if p := h.pending(); p.Task != task || !p.ConfirmedAt.IsZero() {
		h.t.Fatalf("pending = %+v, want task %q pending and unconfirmed", p, task)
	}
}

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

func wantNoTakeBackRetirement(h *harness) {
	h.t.Helper()
	for _, write := range h.store.deliveryLog() {
		if strings.HasPrefix(write, "retire ") {
			h.t.Errorf("the store retired a delivery: %s", write)
		}
	}
}
