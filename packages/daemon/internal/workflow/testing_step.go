package workflow

import (
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// atPlanTestingStep says whether s's task stands at step, at the step of a role the plan defines
// whose type is testing: the workflow core decides that step's move on the check states, as it
// decides the tester's in testing.
func (s TaskScope) atPlanTestingStep() bool {
	if s.at() != phase.Step {
		return false
	}
	step, ok := s.walk.stepAt(s.walk.Place)
	return ok && step.Type == plan.TypeTesting
}
