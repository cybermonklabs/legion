package claim

type Token string

type Agent string

type Role string

const (
	RoleArchitect   Role = "architect"
	RolePlanner     Role = "planner"
	RoleImplementer Role = "implementer"
	RoleTester      Role = "tester"
	RoleReviewer    Role = "reviewer"
	RoleMerger      Role = "merger"
	RoleRetro       Role = "retro"
)

const RoleSubOwner Role = "sub-owner"

const RoleController Role = "controller"
