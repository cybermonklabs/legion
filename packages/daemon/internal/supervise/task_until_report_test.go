package supervise

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// phaseTaskTaken is a claim whose running turn took a phase task, and the step's record: reported
// says that the completion is in, after which the step stands no more.
func phaseTaskTaken(t *testing.T) (h *harness, reported *atomic.Bool) {
	t.Helper()
	h, reported = newHarness(t), &atomic.Bool{}
	h.m.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return !reported.Load(), nil }
	h.deps.StepStands = h.m.deps.StepStands
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", ID: "row-1", Phase: phase.Implementing, Generation: 1,
		Entry: 1, PhaseAssignment: true, PhaseAssignmentEntry: 1})
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	return h, reported
}

func wantCurrent(t *testing.T, h *harness, when string) {
	t.Helper()
	if got := h.currentTask(); got.Delivery.ID != "row-1" || !got.Started() {
		t.Fatalf("%s the current task = %+v, want row-1, started", when, got)
	}
}

func TestATaskWithNoReportOutlivesItsTurnAndGoesOutNoSecondTime(t *testing.T) {
	t.Parallel()
	h, _ := phaseTaskTaken(t)
	sent := len(h.tasks.all())
	h.must(StreamTurnEnd{Claim: h.token})
	wantCurrent(t, h, "after a clean turn with no report")
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	wantCurrent(t, h, "after a later turn of the agent's own")
	if got := len(h.tasks.all()); got != sent {
		t.Errorf("the daemon published the started task %d more times, want none while the same process has it", got-sent)
	}
}

func TestARefusalReportedAfterItsTurnEndedLosesNoTask(t *testing.T) {
	t.Parallel()
	h, _ := phaseTaskTaken(t)
	h.must(StreamTurnEnd{Claim: h.token})
	h.must(keyedCopyRefusal(h, 1, "row-1"))
	if got := h.currentTask(); got.Delivery.ID != "row-1" {
		t.Fatalf("after a refusal that came once its turn had ended the current task = %+v, want row-1 still there", got)
	}
}

func TestAStartedTaskWithNoReportContinuesInANewProcess(t *testing.T) {
	t.Parallel()
	h, _ := phaseTaskTaken(t)
	h.must(StreamTurnEnd{Claim: h.token})
	h.dies()
	h.wantState(StateLaunching)
	h.connect()
	h.register()
	h.ready()
	if got := h.currentTask(); !got.Delivery.Relaunch() || !got.More {
		t.Fatalf("in the process that replaced a dead one the answer = %+v, want the note of the restart first, and that there is more", got)
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.must(StreamTurnEnd{Claim: h.token})
	wantCurrent(t, h, "once the new process has read the note")
}

func TestAReportedTaskEndsAndNeverStartsAgain(t *testing.T) {
	t.Parallel()
	h, reported := phaseTaskTaken(t)
	reported.Store(true)
	h.must(StreamTurnEnd{Claim: h.token})
	h.must(keyedCopyRefusal(h, 1, "row-1"))
	if got := h.currentTask(); got.Delivery.ID != "" || h.claim().Pending != nil {
		t.Fatalf("after its report the current task = %+v and the claim holds %+v, want neither", got, h.claim().Pending)
	}
	h.restart()
	if got := h.currentTask(); got.Delivery.ID != "" {
		t.Fatalf("after a restart of the daemon the reported task is current again: %+v", got)
	}
}
