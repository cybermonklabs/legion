package supervise

import (
	"testing"
	"time"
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

		})
	}
}
