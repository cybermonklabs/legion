package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
)

// A review round's obligation request (workflow.EffectRound, LEGION 2026-12-17 23:07Z) sends nothing
// at once: the runner neither carries it as a message nor keeps it, so an approval waiting on GitHub
// stays quiet. The composed route opens its obligation (core/daemon's coreEffect), whose work point
// tells the reviewer and whose deadline tells the architect.
func TestARoundIsNotSentAtOnce(t *testing.T) {
	t.Parallel()
	round := workflow.Effect{ID: 7, Kind: workflow.EffectRound, Message: workflow.Message{To: "LEG-7/reviewer", Role: workflow.Reviewer, Body: "b"}}
	if view := (workflowcore.Core{}).Effect(round); view.Carry || view.Keep {
		t.Errorf("the runner's view of round is %+v; want neither carried nor kept", view)
	}
}
