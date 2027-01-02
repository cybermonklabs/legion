package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAReadmittedArchitectIsNotSentTheUnconfirmedTaskOfTheRunBefore(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()
	r.bringUp()

	r.park()
	r.runSuspend()
	r.handBack()
	r.runStarts()
	sent := len(r.prompts())
	r.bringUp()

	prompts := r.prompts()[sent:]
	if len(prompts) == 0 {
		t.Fatalf("the re-admitted architect was sent nothing; it holds")
	}
	if first := prompts[0]; strings.Contains(first.Message, workflow.ArchitectFreshTreeLabel+" 1") || strings.Contains(first.Message, "open at generation 1") {
		t.Fatalf("the re-admitted architect's first prompt is %s: %q, the unconfirmed task of the run re-admission ended, want the task of generation 2",
			first.DeliveryID, first.Message)
	}
}
