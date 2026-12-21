package workflow_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// gen0SettleState gives task a one testing step and two open runs of that place, both of the
// state's own generation, so a settle before a start finds both of them over.
func gen0SettleState(generation int64) workflow.State {
	return workflow.State{
		Issue: "LEG-7", Generation: generation,
		Tasks: []workflow.Task{{
			ID: "a", At: 1, State: workflow.TaskRunning,
			Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester, Claim: "LEG-7/tester"}},
		}},
		OpenRuns: []workflow.OpenRun{
			{Generation: generation, Task: "a", Place: 1, Role: workflow.Tester, Claim: "t"},
			{Generation: generation, Task: "a", Place: 1, Role: workflow.Tester, Claim: "u"},
		},
	}
}

func endStepClaims(effects []workflow.Effect) []string {
	var claims []string
	for _, effect := range effects {
		if effect.Kind == workflow.EffectEndStep {
			claims = append(claims, effect.Step.Claim)
		}
	}
	return claims
}

// A settle before a start ends every open run of the place starting again, whatever its generation.
func TestSettleStartEndsEveryRunOfTheStartingPlace(t *testing.T) {
	next, effects := workflow.Step(gen0SettleState(0), workflow.NewSettleStartAgain(300, "a", 1, 0, ""))
	claims := endStepClaims(effects)
	if len(claims) != 2 || len(next.OpenRuns) != 0 {
		t.Fatalf("generation 0: end_step claims = %v, open runs left = %+v; want both runs ended and none left; effects = %+v",
			claims, next.OpenRuns, effects)
	}
}

// The same runs at generation 1, where no end_step of the pass can be read as a move's.
func TestSettleStartEndsEveryRunOfTheStartingPlaceAtGenerationOne(t *testing.T) {
	next, effects := workflow.Step(gen0SettleState(1), workflow.NewSettleStartAgain(300, "a", 1, 0, ""))
	claims := endStepClaims(effects)
	if len(claims) != 2 || len(next.OpenRuns) != 0 {
		t.Fatalf("control: end_step claims = %v, open runs left = %+v; effects = %+v", claims, next.OpenRuns, effects)
	}
}
