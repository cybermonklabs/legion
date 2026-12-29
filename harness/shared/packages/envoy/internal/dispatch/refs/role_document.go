package refs

// RoleDocumentCandidates is the relation a query reads in place of the artifacts table to find the
// document that plays role on an issue: the row that holds the role and the row at the role's slug.
// No one index serves both, so a condition that joins them with `or` reads every document of the
// issue. Here each is one row of a unique index (artifacts_issue_role, artifacts_ref_key_key), and
// the query's own condition still decides whether either plays the role.
//
// It serves the present alone. At a cut the role is computed (package asof), and no index holds it.
func RoleDocumentCandidates(issue, role, slug string) string {
	return `(
			select * from artifacts where issue_key = ` + issue + ` and role = '` + role + `'
			union all
			select * from artifacts where ref_key = ` + issue + ` || '/` + slug + `' and role is distinct from '` + role + `'
		)`
}
