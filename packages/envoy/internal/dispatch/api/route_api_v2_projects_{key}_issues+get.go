package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/issues", Auth: authAny, Versions: onlyV2,
		Read:                declaredRead("GET /api/v1/issues"),
		RequiresSeenProject: true,
		Description: "List one project's issues, filtered: the rows GET /api/v2/issues?project={key} answers for the " +
			"same filters. " + issueListText + " A project that does not exist or that the caller cannot see answers 404 PROJECT_NOT_FOUND before filters are checked.",
		Handler:  s.listProjectIssuesV2,
		Resource: "issues", Kind: kindCollection, Key: "{key}",
		TimeFields:  v2IssueTimes,
		Query:       projectIssuesV2Query{},
		Shape:       routeShape{Status: http.StatusOK, Response: page[displaymodel.IssueSummary]{}},
		List:        v2IssueList,
		Authorities: []authorityRule{issuePinnedAuthority},
		Refusals:    issueListRefusals(projectMissingRefusal),
	}
})
