package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/issues", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/issues"),
		Description: "List one project's issues, filtered: the rows GET /api/v2/issues?project={key} answers for the " +
			"same filters and sort. " + issueListText + " 404 PROJECT_NOT_FOUND for a project that does not exist or that the reader may not see.",
		Handler:          s.listProjectIssuesV2,
		TestServerTiming: true,
		Resource:         "issues", Kind: kindCollection, Key: "{key}",
		TimeFields:  v2IssueTimes,
		Query:       projectIssuesV2Query{},
		Shape:       routeShape{Status: http.StatusOK, Response: issueListPageV2{}},
		List:        v2IssueList,
		Authorities: []authorityRule{issuePinnedAuthority, issueAssigneeMeAuthority},
		Refusals:    issueListRefusals(projectMissingRefusal),
	}
})
