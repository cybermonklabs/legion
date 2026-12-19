//go:build leancore && cgo

package workflowcore

import (
	"fmt"

	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/leanstep"
)

// Spike: every runner's composed step is the Lean-compiled Daemon.stepWorkflow. The step type has no
// error, so a state or event the Lean step does not decode panics here (hardening ledger: production
// needs a step that returns the error to ComposedStep).
func init() {
	stepWorkflow = func(s composed.WorkflowState, e composed.WorkflowEvent) (composed.WorkflowState, []composed.WorkflowEffect) {
		next, effects, err := leanstep.StepWorkflow(composed.DefaultLimits(), s, e)
		if err != nil {
			panic(fmt.Sprintf("the Lean-compiled composed step: %v", err))
		}
		return next, effects
	}
}

// LeanCoreLinked says this build answers each step with the Lean-compiled step.
const LeanCoreLinked = true
