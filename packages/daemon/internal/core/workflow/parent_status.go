package workflow

type ParentStatusDecision string

const (
	ParentStatusExecution     ParentStatusDecision = "execution"
	ParentStatusWaitForChild  ParentStatusDecision = "wait_for_child"
	ParentStatusWaitForChecks ParentStatusDecision = "wait_for_checks"
	ParentStatusWriteDone     ParentStatusDecision = "write_done"
	ParentStatusNoWrite       ParentStatusDecision = "no_write"
)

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

func IncompleteSubtree(childDone bool, subtreeDone, subtreeTotal int) bool {
	return !childDone || subtreeDone < subtreeTotal
}
