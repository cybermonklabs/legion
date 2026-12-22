// Package childwait is the one rule of how an issue's unbound open children bear on its tasks. The
// workflow core, the engine and the admission pass's reads each ask it, so none of them spells it
// again. It lives apart from the workflow core because the record package reads it too, and the
// core's tests import the record package.
package childwait

// Inputs reports whether the issue's unbound open children are inputs of its work: only of the task
// of the default one-task plan, which stands for the whole issue's integration. In a plan an owner
// gave, no task waits on an unbound child, a task the plan names default among them.
func Inputs(explicitPlan bool) bool {
	return !explicitPlan
}

// Hold reports whether the issue's unbound open children hold a boundary of its work: they are
// its inputs, and its own pull request has not merged to main, after which their merges no longer
// reach it. Included work can still hold the issue's close either way.
func Hold(explicitPlan, ownPullMerged bool) bool {
	return Inputs(explicitPlan) && !ownPullMerged
}

// AcceptanceHold identifies the work that holds sign-off or the start after the task's steps.
type AcceptanceHold uint8

const (
	AcceptanceUnheld AcceptanceHold = iota
	AcceptanceBeneath
	AcceptanceResting
	AcceptanceOpenChild
)

// HoldAcceptance gives precedence to work already running under the parent, then to
// roots that rest on its approval, then to open Dispatch children.
func HoldAcceptance(explicitPlan, ownPullMerged, beneath, resting, open bool) AcceptanceHold {
	children := Hold(explicitPlan, ownPullMerged)
	switch {
	case children && beneath:
		return AcceptanceBeneath
	case resting:
		return AcceptanceResting
	case children && open:
		return AcceptanceOpenChild
	default:
		return AcceptanceUnheld
	}
}

// HoldsStart reports whether open children hold a start of to not yet owed: they hold the issue's
// work (Hold), the issue does not wait on its children already, and a start of to can wait.
func HoldsStart(explicitPlan, ownPullMerged, waiting bool, to string) bool {
	return Hold(explicitPlan, ownPullMerged) && !waiting && StartPhase(to)
}

// StartPhase reports whether starting this phase can wait for child work.
func StartPhase(p string) bool {
	switch p {
	case "planning", "implementing", "testing", "reviewing", "step", "accepting":
		return true
	}
	return false
}

// TerminalPhase reports whether the saved start follows the task's final step.
func TerminalPhase(p string) bool { return p == "retro" || p == "merging" }
