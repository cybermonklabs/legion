package daemon

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestAReadmittedArchitectIsNotSentTheUnconfirmedTaskOfTheRunBefore(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()
	r.bringUp()
	held := r.machine().Claim().Pending
	if held == nil || held.Generation != 1 || !held.ConfirmedAt.IsZero() {
		t.Fatalf("the architect's task before the park = %#v, want its generation-1 task, sent and unconfirmed", held)
	}

	r.park()
	r.runSuspend()
	r.handBack()
	r.runStarts()
	sent := len(r.prompts())
	r.bringUp()

	prompts := r.prompts()[sent:]
	if len(prompts) == 0 {
		t.Fatalf("the re-admitted architect was sent nothing; it holds %#v", r.machine().Claim().Pending)
	}
	if first := prompts[0]; strings.Contains(first.Message, workflow.ArchitectFreshTreeLabel+" 1") || strings.Contains(first.Message, "open at generation 1") {
		t.Fatalf("the re-admitted architect's first prompt is %s: %q, the unconfirmed task of the run re-admission ended, want the task of generation 2",
			first.DeliveryID, first.Message)
	}
	if pending := r.machine().Claim().Pending; pending != nil && pending.Generation != 2 {
		t.Fatalf("the re-admitted architect holds %#v, want nothing of generation 1", pending)
	}
}
