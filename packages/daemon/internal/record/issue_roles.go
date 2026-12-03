package record

import "github.com/sjawhar/legion/daemon/internal/claim"

// IssueRoles is every role whose claim an issue may hold, read from rows, its phases rows:
// Legion's six (claim.Roles), whether or not each ever ran, then each role the deployment defines
// that the rows name, in the order the rows come (by role). A start raises an entry on its role's
// row (workflow's enter), so a role that ran on the issue has a row, and the row stays when a
// later version of the plan drops the task that named the role. It is the one reading of an
// issue's roles, which workflow's claimTargets takes beside the issue's stored claims
// (Store.IssueClaims) for a close, a linger and its end, and the stop of a carried child's old
// tree: a row for each stored claim, which names it only where it is not its role's own token,
// and a row by role for each role whose worker claim is none of those, so a claim of a role of
// the deployment is reached wherever one of Legion's is.
func IssueRoles(rows []PhaseRow) []claim.Role {
	roles := append([]claim.Role{}, claim.Roles...)
	for _, row := range rows {
		if claim.IsDeploymentRole(row.Role) {
			roles = append(roles, row.Role)
		}
	}
	return roles
}
