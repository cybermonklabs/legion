package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAReadmittedArchitectIsNotToldTheTaskThatWaitedInTheRunBefore(t *testing.T) {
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
	r.bringUp()

	heard := r.hears()
	if len(heard) != 1 || strings.Contains(heard[0], workflow.ArchitectFreshTreeLabel+" 1") || strings.Contains(heard[0], "open at generation 1") {
		t.Fatalf("the re-admitted architect heard %q, want the task of generation 2 alone: the task of generation 1 waited as its run ended", heard)
	}
}
