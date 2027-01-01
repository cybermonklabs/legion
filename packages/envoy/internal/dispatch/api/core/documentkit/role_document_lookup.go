package documentkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

// roleDocumentFrom follows the columns of a select that finds, at the present, the document that
// plays role on an issue, in the artifacts table aliased alias with joins after it. A document with
// no role can stand under the role's slug beside the one that holds the role, so a query that takes
// one row ends in roleHolderFirst, after any condition of its own.
func RoleDocumentFrom(alias, joins, issue, role string) string {
	return ` from ` + refs.RoleDocumentCandidates(issue, role, model.RoleDocumentSlugs[role]) + ` ` + alias + joins + `
		where ` + alias + `.issue_key = ` + issue + ` and ` + inboxsql.DocumentRolePredicate(alias, role)
}

const RoleHolderFirst = ` order by role nulls last limit 1`
