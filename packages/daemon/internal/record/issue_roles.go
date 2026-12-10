package record

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// IssueRoles is every role whose claim an issue may hold, read from rows, its phases rows:
// Legion's six (claim.Roles), then each other role the rows name once. A started step writes a
// phase row for its reports even though its entry belongs to its stored run. A later plan that
// drops that role leaves the row, so closing or stopping a carried tree still reaches its claim.
func IssueRoles(rows []PhaseRow) []claim.Role {
	roles := append([]claim.Role{}, claim.Roles...)
	for _, row := range rows {
		if claim.IsDeploymentRole(row.Role) && !slices.Contains(roles, row.Role) {
			roles = append(roles, row.Role)
		}
	}
	return roles
}
