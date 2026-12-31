package core

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// kept for one release: steps-write-admits
// kept for one release: check-narrowings
func GatedStepsWithout(steps []string) []string {
	if !slices.Contains(steps, inboxsql.RetiredDecisionsStep) {
		return steps
	}
	kept := slices.DeleteFunc(slices.Clone(steps), func(step string) bool { return step == inboxsql.RetiredDecisionsStep })
	if len(kept) == 0 {
		return []string{model.GatedStepSpec}
	}
	return kept
}
