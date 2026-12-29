package claim

func IsTreeRoot(issue, tree string) bool { return issue == tree }

func IsTreeArchitect(role Role, issue, tree string) bool {
	return role == RoleArchitect && IsTreeRoot(issue, tree)
}

func OwnsPlan(role Role) bool { return role == RoleArchitect }

func StartGeneration(role Role, issue, tree string, generation, treeRun uint64) uint64 {
	if IsTreeArchitect(role, issue, tree) && treeRun != 0 {
		return treeRun
	}
	return generation
}

func IsController(role Role, issue, tree string) bool {
	return role == RoleController && issue == "" && tree == ""
}
