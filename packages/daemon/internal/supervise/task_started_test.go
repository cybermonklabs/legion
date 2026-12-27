package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func pendingPhaseTask(t *testing.T, state ClaimState) *harness {
	t.Helper()
	h := newHarness(t)
	h.reach(StateReady)
	if state == StateWorking {
		h.must(StreamTurnStart{Claim: h.token})
	}
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", ID: "row-1", Phase: phase.Implementing, Generation: 1,
		Entry: 1, PhaseAssignment: true, PhaseAssignmentEntry: 1})
	return h
}

func (h *harness) started(id string) error {
	h.t.Helper()
	err := h.m.TaskStarted(h.t.Context(), h.claim(), id)
	h.settle(h.m)
	return err
}

func TestAStartReportedInATurnIsRecordedOnce(t *testing.T) {
	t.Parallel()
	h := pendingPhaseTask(t, StateWorking)
	if got := h.currentTask(); got.Started() {
		t.Fatalf("control: the task is started before anyone said so: %+v", got)
	}
	if err := h.started("row-1"); err != nil {
		t.Fatal(err)
	}
	if got := h.currentTask(); !got.Started() {
		t.Fatalf("after the report in the turn the task = %+v, want it started", got)
	}
	at, writes := h.pending().ConfirmedAt, len(h.store.deliveryLog())
	if err := h.started("row-1"); err != nil {
		t.Fatalf("a repeat of the report was refused: %v", err)
	}
	if h.pending().ConfirmedAt != at || len(h.store.deliveryLog()) != writes {
		t.Errorf("a repeat of the report wrote again: %v", h.store.deliveryLog()[writes:])
	}
	h.must(StreamTurnEnd{Claim: h.token})
	if err := h.started("row-1"); err != nil {
		t.Errorf("a repeat after the turn's end was refused: %v", err)
	}
	wantCurrent(t, h, "after the turn that took it with no card")
}

func TestAStartReportedBeforeItsTurnsStartWaitsForThatTurn(t *testing.T) {
	t.Parallel()
	h := pendingPhaseTask(t, StateReady)
	if err := h.started("row-1"); err != nil {
		t.Fatal(err)
	}
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("the report settled the task with no turn seen: %+v", p)
	}
	h.must(StreamTurnStart{Claim: h.token})
	wantCurrent(t, h, "once its turn has started")
}

func TestAStartOfATaskThatIsNotCurrentIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	h := pendingPhaseTask(t, StateWorking)
	h.must(StreamTurnStart{Claim: h.token})
	before := h.pending()
	for _, id := range []string{"", "row-0"} {
		if err := h.started(id); !errors.Is(err, ErrTaskNotCurrent) {
			t.Errorf("the start of %q = %v, want %v", id, err, ErrTaskNotCurrent)
		}
	}
	asker := h.claim()
	asker.Generation--
	if err := h.m.TaskStarted(t.Context(), asker, "row-1"); !errors.Is(err, ErrTaskNotCurrent) {
		t.Errorf("the start from an earlier launch = %v, want %v", err, ErrTaskNotCurrent)
	}
	if after := h.pending(); after.ConfirmedAt != before.ConfirmedAt || h.m.asked.delivery != "" {
		t.Errorf("a refused start changed the task from %+v to %+v and marked %q", before, after, h.m.asked.delivery)
	}
}
