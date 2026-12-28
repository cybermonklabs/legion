package supervise

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestAPhaseTaskGoesToItsWorkerAtOnceWhileTheWorkerReportsAJobOfItsOwn(t *testing.T) {
	const task = "implement task b"
	for _, receiver := range []struct {
		name    string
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
			if len(prompts) != receiver.prompts+1 || prompts[len(prompts)-1].Message != task {
				t.Fatalf("the implementer was prompted %+v, want its phase task at once; its machine logged:\n%s",
					prompts, h.logs.String())
			}
			if p := h.pending(); !p.Prompted {
				t.Fatalf("the implementer's task %+v is not marked prompted", p)
			}
		})
	}
}
