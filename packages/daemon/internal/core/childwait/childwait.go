// Package childwait defines which work boundaries can wait on an unbound issue child.
package childwait

// Needed reports whether an unbound child is an input of the default integration task.
// In either case, included work can still hold the issue's close.
func Needed(explicitPlan, ownPullMerged bool) bool {
	return !explicitPlan && !ownPullMerged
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
