package supervise

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func (h *harness) currentTask() CurrentTask {
	h.t.Helper()
	got, err := h.m.CurrentTask(h.t.Context(), h.claim())
	if err != nil {
		h.t.Fatalf("read the current task: %v", err)
	}
	return got
}

func TestTheCurrentTaskIsAnsweredInARunningTurnAndTheQuestionChangesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", Phase: phase.Implementing, Generation: 1})
	before, writes := h.claim(), len(h.store.deliveryLog())

	first, again := h.currentTask(), h.currentTask()

	if first.Delivery.ID != h.pending().ID || !strings.Contains(first.Text, "implement the plan") || first.Started() || first.Held != "" {
		t.Fatalf("the current task in a running turn = %+v, want the task delivered into it, not started", first)
	}
	if !reflect.DeepEqual(first, again) {
		t.Errorf("a second question answered %+v, want the first answer %+v", again, first)
	}
	if after := h.claim(); !reflect.DeepEqual(before, after) || len(h.store.deliveryLog()) != writes || h.m.asked.delivery != "" {
		t.Errorf("the questions changed the claim from %+v to %+v, wrote %v and marked %q; want no change", before, after,
			h.store.deliveryLog()[writes:], h.m.asked.delivery)
	}
}

func TestTheCurrentTaskSaysWhetherItsAgentHasStartedIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	if got := h.currentTask(); got.Delivery.ID == "" || !got.Started() {
		t.Fatalf("the current task after its take = %+v, want it started", got)
	}
}

func TestAReplacedTaskIsNeverTheCurrentTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	replaced := h.currentTask().Delivery.ID
	h.must(RequestDeliver{Claim: h.token, Task: "the newer phase start", ID: "row-2", Generation: 8})
	got := h.currentTask()
	if got.Delivery.ID != "row-2" || got.Started() || !strings.Contains(got.Text, "the newer phase start") || !strings.Contains(got.Text, replaced) {
		t.Fatalf("after its replacement the current task = %+v, want row-2, not started, naming the task it replaces, %s", got, replaced)
	}
}

func TestAHeldOrMovedClaimIsAnsweredNoTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		hold func(*harness) Claim
		want TaskHold
	}{
		{"a project pause", func(h *harness) Claim {
			h.m.deps.Paused = func() (int64, bool) { return 7, true }
			return h.claim()
		}, TaskHeldByPause},
		{"a release of the project's pods", func(h *harness) Claim {
			h.m.deps.ProjectReleaseHolds = func() bool { return true }
			return h.claim()
		}, TaskHeldByRelease},
		{"an asker of an earlier launch", func(h *harness) Claim {
			asker := h.claim()
			asker.Generation--
			return asker
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateWorking)
			h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
			got, err := h.m.CurrentTask(t.Context(), tc.hold(h))
			if err != nil || got.Held != tc.want || got.Delivery.ID != "" || got.Text != "" {
				t.Fatalf("the current task = %+v, %v; want no task, held by %q", got, err, tc.want)
			}
		})
	}
}
