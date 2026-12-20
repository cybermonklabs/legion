package workflowcore_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
)

// A review round's obligation request (workflow.EffectRound) sends nothing: the runner neither
// carries it nor keeps it, so an approval waiting on GitHub stays quiet. Main's engine sends no
// such message, and no obligation is opened on it.
func TestARoundIsNotSentAtOnce(t *testing.T) {
	t.Parallel()
	round := workflow.Effect{ID: 7, Kind: workflow.EffectRound, Message: workflow.Message{To: "LEG-7/reviewer", Role: workflow.Reviewer, Body: "b"}}
	if view := (workflowcore.Core{}).Effect(round); view.Carry || view.Keep {
		t.Errorf("the runner's view of round is %+v; want neither carried nor kept", view)
	}
}

// An effect kind the runner has no rule for is not lost: the runner's view carries it, and its
// carry refuses it with an error that names the kind, so the apply fails. The round above is the
// control: a kind the runner drops by name stays uncarried.
func TestAnEffectKindWithNoRuleFailsItsCarry(t *testing.T) {
	t.Parallel()
	unlisted := workflow.Effect{ID: 9, Kind: "unlisted"}
	if view := (workflowcore.Core{}).Effect(unlisted); !view.Carry || view.Keep {
		t.Fatalf("the runner's view of an unlisted kind is %+v; want it carried and not kept, so its carry refuses it", view)
	}
	err := (workflowcore.Core{}).Carry(t.Context(), nil, "LEG-7", 0, unlisted)
	if err == nil || !strings.Contains(err.Error(), `"unlisted"`) {
		t.Fatalf("carrying an unlisted kind answered %v; want a refusal that names the kind", err)
	}
}
