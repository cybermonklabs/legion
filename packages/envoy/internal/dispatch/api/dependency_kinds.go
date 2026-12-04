package api

// dependencyKind is a set of the dependency writes a request makes. A PATCH may set several
// bits; a create can set at most one. Each bit matches one row of the dependency lock table.
type dependencyKind uint8

const (
	dependencyBlockedBy dependencyKind = 1 << iota
	dependencyReparentKind
	dependencyPriority
	dependencyAcceptance
	dependencyCreateUnderParentWithBlocker
	dependencyCreateUnderParent
	dependencyCreateWithBlockerOnly
	dependencyAdvances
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
	default:
		return "unknown dependency write kind"
	}
}

func patchDependencyKinds(input updateIssueInput, parentProvided, priorityProvided bool) dependencyKind {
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
	return kinds
}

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
