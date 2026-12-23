package core

import "fmt"

// The phase spellings the workflow core, internal/phase and the stored rows share. This leaf imports
// no other Legion package, so the workflow core, internal/phase and internal/claim each take their
// spellings from it, and none of them imports another for a word.
const (
	PhaseAdmitted     = "admitted"
	PhasePlanning     = "planning"
	PhaseImplementing = "implementing"
	PhaseTesting      = "testing"
	PhaseReviewing    = "reviewing"
	PhaseStep         = "step"
	PhaseAccepting    = "accepting"
	PhaseRetro        = "retro"
	PhaseMerging      = "merging"
	PhaseVerifying    = "verifying"
	PhaseDone         = "done"
	PhaseHeld         = "held"
)

// The spellings of Legion's six roles, which the workflow core and internal/claim share.
const (
	RoleArchitect   = "architect"
	RolePlanner     = "planner"
	RoleImplementer = "implementer"
	RoleTester      = "tester"
	RoleReviewer    = "reviewer"
	RoleMerger      = "merger"
)

// NoStepOfPlanWords is the refusal of a completion from role on issue whose plan holds no task the
// completion is of. The completion route (intake.NoStepOfPlan) and the workflow core answer it alike.
func NoStepOfPlanWords(role, issue string) string {
	return fmt.Sprintf("the %s's agent runs no step of any task of the plan of %s, so the completion completes no phase; this completion changed nothing", role, issue)
}

// NotTheStepsWorkerWords is the refusal of a completion from claim, a claim of role on issue, whose
// step another claim, worker, works. The completion route (intake.StepWorkerFence) and the workflow
// core answer it alike.
func NotTheStepsWorkerWords(claim, role, issue, worker string) string {
	return fmt.Sprintf("%s is a claim of the %s of %s, and %s works its step: only that claim's completion reports the step; this completion changed nothing", claim, role, issue, worker)
}

// InvalidReturnToWords is the refusal of a completion whose returnTo is below 1 and so names no step
// of a task. The completion route (intake.InvalidReturnTo) and the workflow core answer it alike.
func InvalidReturnToWords(returnTo int64) string {
	return fmt.Sprintf("returnTo is %d, and it names a step of the task by its place, 1 for its first; nothing was recorded", returnTo)
}
