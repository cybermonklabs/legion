package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/issues"),
		Description: "List the issues, filtered. project=<key>, repeatable, keeps those projects' " +
			"issues, with no default project; sort=rank reads board order across all matching projects. " +
			"GET /api/v2/projects/{key}/issues lists one project's. ref=<KEY or " +
			"owner/repo#n> keeps the issue a key names, or the issues linked to that GitHub issue or pull request (an " +
			"issue imported from it, or one a link names), none where nothing is; any other ref is 400 " +
			"INVALID_ISSUE_REF. " + issueListText + " " + issueListPositionText,
		Handler:          s.listIssuesV2,
		TestServerTiming: true,
		Resource:         "issues", Kind: kindCollection, Key: "{key}",
		TimeFields: v2IssueTimes, CrossProject: true,
		Positions:   issueListPositions,
		Query:       issueListV2Query{},
		Shape:       routeShape{Status: http.StatusOK, Response: issueListPageV2{}},
		List:        v2IssueList,
		Authorities: []authorityRule{issuePinnedAuthority, issueAssigneeMeAuthority},
		Refusals:    issueListRefusals(issueRefInvalidRefusal, positionRefusal),
	}
})
