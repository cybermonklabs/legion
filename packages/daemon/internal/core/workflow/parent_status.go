package workflow

type ParentStatusDecision string

const (
	ParentStatusExecution     ParentStatusDecision = "execution"
	ParentStatusWaitForChild  ParentStatusDecision = "wait_for_child"
	ParentStatusWaitForChecks ParentStatusDecision = "wait_for_checks"
	ParentStatusWriteDone     ParentStatusDecision = "write_done"
	ParentStatusNoWrite       ParentStatusDecision = "no_write"
)

// DecideParentStatus uses Dispatch's observed status and graph, not the daemon's phase.
func DecideParentStatus(ownTasksOpen, graphKnown, descendantsOpen, checksPass, alreadyDone bool) ParentStatusDecision {
	switch {
	case alreadyDone:
		return ParentStatusNoWrite
	case ownTasksOpen:
		return ParentStatusExecution
	case !graphKnown:
		return ParentStatusNoWrite
	case descendantsOpen:
		return ParentStatusWaitForChild
	case !checksPass:
		return ParentStatusWaitForChecks
	default:
		return ParentStatusWriteDone
	}
}

// IncompleteSubtree includes the direct child and every Dispatch descendant of it.
func IncompleteSubtree(status string, done, total int) bool {
	return status != "done" || done < total
}
