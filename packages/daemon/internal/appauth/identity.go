package appauth

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// AppRoleFor is the one role-to-App decision. Keep this switch exhaustive over every claim.Role
// constant: the six of claim.Roles, and the two roles that are none of them, the project
// controller and the sub-owner (claim.RoleSubOwner). A role that can write an issue branch uses
// implement. Every role that writes no issue branch uses review: each verdict-only role, the
// controller, and the sub-owner, which writes the parts of a plan in Dispatch.
func AppRoleFor(role claim.Role) AppRole {
	switch role {
	case claim.RoleArchitect, claim.RolePlanner, claim.RoleTester, claim.RoleReviewer, claim.RoleController, claim.RoleSubOwner:
		return Review
	case claim.RoleImplementer, claim.RoleMerger:
		return Implement
	}
	panic(fmt.Sprintf("AppRoleFor: unsupported claim role %q", role))
}
