package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues", Auth: authAny, Versions: onlyV2,
		Sight: sightFiltered,
		Read:  declaredRead("GET /api/v1/issues"),
		Description: "List the issues, filtered. project=<key>, repeatable, keeps those projects' " +
			"issues, with no default project; GET /api/v2/projects/{key}/issues lists one project's. ref=<KEY or " +
			"owner/repo#n> keeps the issue a key names, or the issues linked to that GitHub issue or pull request (an " +
			"issue imported from it, or one a link names), none where nothing is; any other ref is 400 " +
			"INVALID_ISSUE_REF. " + issueListText +
			" With sort=rank and no offset or route_status, next_cursor continues from the last row. " +
			"Send it as cursor. It is base64url JSON with rank, created_at and key, and is absent on the last page.",
		Handler:  s.listIssuesV2,
		Resource: "issues", Kind: kindCollection, Key: "{key}",
		TimeFields: v2IssueTimes, CrossProject: true,
		Query:       issueListV2Query{},
		Shape:       routeShape{Status: http.StatusOK, Response: issueCollectionPage{}},
		List:        v2IssueList,
		Authorities: []authorityRule{issuePinnedAuthority},
		Refusals:    issueListRefusals(issueRefInvalidRefusal),
	}
})
