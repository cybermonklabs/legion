package workflowcore_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
)

func TestARoundIsNotSentAtOnce(t *testing.T) {
	t.Parallel()
	round := workflow.Effect{ID: 7, Kind: workflow.EffectRound, Message: workflow.Message{To: "LEG-7/reviewer", Role: workflow.Reviewer, Body: "b"}}
	if view := (workflowcore.Core{}).Effect(round); view.Carry || view.Keep {
		t.Errorf("the runner's view of round is %+v; want neither carried nor kept", view)
	}
}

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
