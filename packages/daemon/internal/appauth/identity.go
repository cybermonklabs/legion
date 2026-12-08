package appauth

import (
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

// DeploymentApps is each role the deployment defines in its settings (`roles`) with the App its
// github_app names.
type DeploymentApps map[claim.Role]AppRole

// ErrRoleNotDefined is AppRoleFor's answer for a role that is none of Legion's and that the
// deployment does not define either: such a role acts as no App.
var ErrRoleNotDefined = errors.New("the deployment defines no such role")

// AppRoleFor is the one role-to-App decision. Keep this switch exhaustive over every claim.Role
// constant: the six of claim.Roles, and the two roles that are none of them, the project
// controller and the sub-owner (claim.RoleSubOwner). A role that can write an issue branch uses
// implement. Every role that writes no issue branch uses review: each verdict-only role, the
// controller, and the sub-owner, which writes the parts of a plan in Dispatch. The deployment's
// map never overrides one of these. Every other role acts as the App deployed names for it, and a
// role deployed does not name is ErrRoleNotDefined.
func AppRoleFor(role claim.Role, deployed DeploymentApps) (AppRole, error) {
	switch role {
	case claim.RoleArchitect, claim.RolePlanner, claim.RoleTester, claim.RoleReviewer, claim.RoleController, claim.RoleSubOwner:
		return Review, nil
	case claim.RoleImplementer, claim.RoleMerger:
		return Implement, nil
	}
	if app, ok := deployed[role]; ok {
		return app, nil
	}
	return "", fmt.Errorf("the role %s is none of Legion's, and %w", role, ErrRoleNotDefined)
}
