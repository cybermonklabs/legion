package supervise

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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
	memory.Step = stored.Step
	if memory.Pending != nil && stored.Pending != nil {
		memory.Pending.ShimRecord, memory.Pending.IssuedSends = stored.Pending.ShimRecord, stored.Pending.IssuedSends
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

func TestATakeBackTheStoreRefusedIsWrittenBeforeItsTaskIsRetired(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refuses int
	}{
		{"the store answers again before the retirement", 0},
		{"the store goes on refusing the take-back", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, before := workingClaimBeforeTakeBack(t)
			failProviderTakeBack(h)
			wantTakeBackPending(h, before.Pending.Task)
			task := *before.Pending
			writes := h.store.deliveryLog()
			stopped := func() (bool, error) { return h.m.RetireStoppedTask(h.ctx, task.Phase, task.Generation, task.Entry) }

			for range tc.refuses {
				if retired, err := stopped(); retired || !errors.Is(err, errBoom) {
					t.Fatalf("the retirement while the store refuses the take-back answered %t, %v; want no retirement and %v", retired, err, errBoom)
				}
				wantTakeBackPending(h, task.Task)
				if log := h.store.deliveryLog(); !slices.Equal(log, writes) {
					t.Fatalf("delivery log = %v, want nothing written after %v while the store refuses the take-back", log, writes)
				}
			}

			h.store.fail("PutDelivery", nil)
			if retired, err := stopped(); !retired || err != nil {
				t.Fatalf("the retirement once the store answers = %t, %v; want the task retired", retired, err)
			}
			log, want := h.store.deliveryLog()[len(writes):], []string{"put " + task.ID, "retire " + task.ID}
			if len(log) < len(want) || !slices.Equal(log[:len(want)], want) {
				t.Fatalf("once the store answered it was written %v, want the take-back and then the retirement %v first", log, want)
			}
			if held := h.claim().Pending; held != nil && held.ID == task.ID {
				t.Fatalf("the claim still holds %s after its task was retired", held.ID)
			}
		})
	}
}

func TestANewerTaskReplacesTheOneWhoseTakeBackTheStoreRefusedOnceItAnswers(t *testing.T) {
	t.Parallel()
	h := carriedTaskEnded(t, runtime.BackendCodex)
	h.store.fail("PutDelivery", errBoom)
	if _, err := h.m.HandleTurnOutcome(h.ctx, RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
		Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429}); !errors.Is(err, errBoom) {
		t.Fatalf("the refused turn's outcome returned %v, want its take-back's write to fail with %v", err, errBoom)
	}
	wantTakeBackPending(h, askedDelivery.Task)
	newer := RequestDeliver{Claim: h.token, ID: "outbox:8", Row: 8, Task: "the newer task", Phase: askedDelivery.Phase,
		Generation: askedDelivery.Generation, Entry: askedDelivery.Entry + 1}
	for range 2 {
		if err := h.handle(newer); !errors.Is(err, errBoom) {
			t.Fatalf("the newer task while the store refuses the take-back returned %v, want %v", err, errBoom)
		}
		wantTakeBackPending(h, askedDelivery.Task)
	}

	h.store.fail("PutDelivery", nil)
	h.must(newer)
	if held := h.pending(); held.ID != newer.ID {
		t.Fatalf("the claim holds %s once the store answered, want the newer task %s", held.ID, newer.ID)
	}
}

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

func TestARefusalsTakeBackOfAnUnconfirmedTaskCarriesNothing(t *testing.T) {
	t.Parallel()
	h := readyPhaseHarness(t)
	h.conn.RefusePrompt(providerRefusal)
	const task = "the task"
	h.must(RequestDeliver{Claim: h.token, Task: task, Phase: phase.Implementing})
	wantTakeBackPending(h, task)

	gated, _, _ := h.sendGated(h.sweepEvent())
	gated.FailPrompt(promptRefusal(agentRefusal))
	h.store.fail("PutDelivery", errBoom)
	h.releaseSend(gated)
	if p := h.pending(); p.SendFailures != 2 || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the re-send, pending = %+v, want two refused sends and no confirmation", p)
	}
	if p := h.store.load(h.token).Pending; p == nil || p.SendFailures != 1 {
		t.Fatalf("after the re-send, stored pending = %+v, want only the first refusal recorded", p)
	}
	wantSuspensionWritesTheClaimAlone(h)
}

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
	wantSuspensionWritesTheClaimAlone(h)
}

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

func wantTakeBackPending(h *harness, task string) {
	h.t.Helper()
	if p := h.pending(); p.Task != task || !p.ConfirmedAt.IsZero() {
		h.t.Fatalf("pending = %+v, want task %q pending and unconfirmed", p, task)
	}
}

func wantSuspensionWritesTheClaimAlone(h *harness) {
	h.t.Helper()
	err := h.handle(RequestEnd{Claim: h.token})
	stored := h.store.load(h.token)
	if stored.State != StateQueued || err != nil {
		h.t.Errorf("suspension returned %v and stored state %s, want nil and %s", err, stored.State, StateQueued)
	}
	h.m.mu.Lock()
	carry := h.m.carriesPending()
	h.m.mu.Unlock()
	if carry {
		h.t.Error("the claim still carries a delivery that was never confirmed")
	}
}

func wantNoTakeBackRetirement(h *harness) {
	h.t.Helper()
	for _, write := range h.store.deliveryLog() {
		if strings.HasPrefix(write, "retire ") {
			h.t.Errorf("the store retired a delivery: %s", write)
		}
	}
}
