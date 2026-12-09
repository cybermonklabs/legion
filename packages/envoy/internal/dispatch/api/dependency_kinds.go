package api

// dependencyKind is a set of the dependency writes a request makes. A PATCH may set several
// bits; a create can set at most one. Each bit matches one row of the dependency lock table.
// The uint16 set includes advances, repo and issue_components changes as well as graph writes.
type dependencyKind uint16

const (
	dependencyBlockedBy dependencyKind = 1 << iota
	dependencyReparentKind
	dependencyPriority
	dependencyAcceptance
	dependencyCreateUnderParentWithBlocker
	dependencyCreateUnderParent
	dependencyCreateWithBlockerOnly
	dependencyAdvances
	dependencyRepo
	dependencyComponents
	dependencyKindCount = iota
)

// Derive the inventory from the bit positions so adding a kind also adds it to the race checks.
var allDependencyKinds = func() [dependencyKindCount]dependencyKind {
	var kinds [dependencyKindCount]dependencyKind
	for i := range kinds {
		kinds[i] = 1 << i
	}
	return kinds
}()

func (kind dependencyKind) String() string {
	switch kind {
	case dependencyBlockedBy:
		return "blocked_by"
	case dependencyReparentKind:
		return "reparent"
	case dependencyPriority:
		return "priority"
	case dependencyAcceptance:
		return "acceptance"
	case dependencyCreateUnderParentWithBlocker:
		return "create_under_parent_with_blocker"
	case dependencyCreateUnderParent:
		return "create_under_parent"
	case dependencyCreateWithBlockerOnly:
		return "create_with_blocker_only"
	case dependencyAdvances:
		return "advances"
	case dependencyRepo:
		return "repo"
	case dependencyComponents:
		return "issue_components"
	default:
		return "unknown dependency write kind"
	}
}

// patchDependencyKinds counts supplied parent, priority and repo fields even when null,
// advances even when empty, a non-null blocked_by list, a supplied components edit, and
// refuse_open_foreign_children when true. Components edits include the inserts and deletes
// of issue_components that change inherited component ownership. A status-change unlink
// supplies parent: null and counts as a reparent; a plain status change or child reopen
// alone is not a dependency write.
func patchDependencyKinds(input updateIssueInput, parentProvided, priorityProvided, repoProvided, componentsProvided bool) dependencyKind {
	var kinds dependencyKind
	if input.BlockedBy != nil {
		kinds |= dependencyBlockedBy
	}
	if parentProvided {
		kinds |= dependencyReparentKind
	}
	if priorityProvided {
		kinds |= dependencyPriority
	}
	if input.RefuseOpenForeignChildren {
		kinds |= dependencyAcceptance
	}
	if input.Advances != nil {
		kinds |= dependencyAdvances
	}
	if repoProvided {
		kinds |= dependencyRepo
	}
	if componentsProvided {
		kinds |= dependencyComponents
	}
	return kinds
}

// createDependencyKinds selects the tree-lock row for a create with a parent or blockers.
// A root with neither returns zero, but every create still reads the fleet and follows
// markDependencyLocks: every insert queues an issue_resolved recompute.
func createDependencyKinds(blockers []string, parentKey string) dependencyKind {
	if parentKey != "" {
		if len(blockers) != 0 {
			return dependencyCreateUnderParentWithBlocker
		}
		return dependencyCreateUnderParent
	}
	if len(blockers) != 0 {
		return dependencyCreateWithBlockerOnly
	}
	return 0
}
