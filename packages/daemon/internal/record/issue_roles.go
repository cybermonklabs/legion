package record

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// IssueRoles is every role whose claim an issue may hold, read from rows, its phases rows:
// Legion's six (claim.Roles), whether or not each ever ran, then each role the deployment or the
// issue's plan defines that the rows name, once, in the order the rows come (by role). A start
// raises an entry on its role's row (workflow's enter), so a role that ran on the issue has a row,
// one for each step it ran where it stands at two steps of a task under the key by step, and the
// row stays when a later version of the plan drops the task that named the role. It is the one
// reading of an issue's roles, which workflow's claimTargets takes beside the issue's stored claims
// (Store.IssueClaims) for a close, a tree's leave from the workflow and the tree's close, and the
// stop of a carried child's old tree: a row for each stored claim, which names it only where it is
// not its role's own token, and a row by role for each role whose worker claim is none of those, so
// a claim of a role of the deployment or of the issue's plan is reached wherever one of Legion's
// is, and once.
func IssueRoles(rows []PhaseRow) []claim.Role {
	roles := append([]claim.Role{}, claim.Roles...)
	for _, row := range rows {
		if claim.IsDeploymentRole(row.Role) && !slices.Contains(roles, row.Role) {
			roles = append(roles, row.Role)
		}
	}
	return roles
}
