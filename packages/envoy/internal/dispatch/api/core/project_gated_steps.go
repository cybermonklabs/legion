package core

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// RetiredDecisionsStep is a removed design-gate step, a root issue's decisions document. No row
// holds it. The writes that admit and drop it name it, so it goes with the last of those.
//
// kept for one release: steps-write-admits
const RetiredDecisionsStep = "decisions"

// kept for one release: steps-write-admits
func GatedStepsWithout(steps []string) []string {
	if !slices.Contains(steps, RetiredDecisionsStep) {
		return steps
	}
	kept := slices.DeleteFunc(slices.Clone(steps), func(step string) bool { return step == RetiredDecisionsStep })
	if len(kept) == 0 {
		return []string{model.GatedStepSpec}
	}
	return kept
}
