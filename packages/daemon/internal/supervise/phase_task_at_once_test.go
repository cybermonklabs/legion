package supervise

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A ready phase task goes to its worker the moment the worker can take it, while the worker
// itself reports an async job of its own: a background job of the receiving worker holds no task.
// The worker is ready with nothing done yet, or idle a minute after a turn of its own. Another
// role's turn, job or owed report reaches this machine through no dependency at all, so those
// cases are the daemon's test (internal/daemon's phase_task_at_once_test.go).
func TestAPhaseTaskGoesToItsWorkerAtOnceWhileTheWorkerReportsAJobOfItsOwn(t *testing.T) {
	const task = "implement task b"
	for _, receiver := range []struct {
		name string
		// before is what the implementer has done, and prompts the prompts it was sent for it.
		before  func(h *harness)
		prompts int
	}{
		{name: "ready", before: func(*harness) {}},
		{name: "idle", prompts: 1, before: func(h *harness) {
			h.reach(StateIdle)
			h.advance(time.Minute)
		}},
	} {
		t.Run(receiver.name, func(t *testing.T) {
			h := readyPhaseHarness(t)
			receiver.before(h)
			h.reportActivity("async-job")

			h.must(RequestDeliver{Claim: testToken, Task: task, Phase: phase.Implementing, Generation: 5})

			prompts := h.prompts()
			if len(prompts) != receiver.prompts+1 || prompts[len(prompts)-1].Message != sentAs(task) {
				t.Fatalf("the implementer was prompted %+v, want its phase task at once; its machine logged:\n%s",
					prompts, h.logs.String())
			}
			if p := h.pending(); !p.Prompted {
				t.Fatalf("the implementer's task %+v is not marked prompted", p)
			}
		})
	}
}
