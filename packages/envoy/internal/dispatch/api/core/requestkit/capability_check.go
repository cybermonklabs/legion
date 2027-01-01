package requestkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type CapabilityCheckAnswer struct {
	Command  string                      `json:"command"`
	Decision string                      `json:"decision" enum:"allowed,denied,at-call"`
	Steps    []core.CapabilityStepAnswer `json:"steps"`
	Gaps     []CapabilityGapAnswer       `json:"gaps"`
}

type CapabilityGapAnswer struct {
	Reason  gapReason `json:"reason" enum:"NO_DECLARATION,INPUT_NOT_DECLARED,ROUTE_NOT_CHOSEN"`
	Input   string    `json:"input,omitempty"`
	Message string    `json:"message"`
}

func StepAnswerOf(step PlannedStep, verdict core.CapabilityStepAnswer) core.CapabilityStepAnswer {
	verdict.Method, verdict.Route = step.Route.Method, step.Route.Pattern
	return verdict
}

func CapabilityDecision(steps []core.CapabilityStepAnswer, gapped bool) string {
	decision := VerdictAllowed
	if gapped {
		decision = verdictAtCall
	}
	for _, step := range steps {
		switch step.Verdict {
		case VerdictDenied:
			return VerdictDenied
		case verdictAtCall:
			decision = verdictAtCall
		}
	}
	return decision
}
