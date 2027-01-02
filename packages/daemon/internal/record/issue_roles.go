package record

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func IssueRoles(rows []PhaseRow) []claim.Role {
	roles := append([]claim.Role{}, claim.Roles...)
	for _, row := range rows {
		if claim.IsPlanRoleName(row.Role) && !slices.Contains(roles, row.Role) {
			roles = append(roles, row.Role)
		}
	}
	return roles
}
