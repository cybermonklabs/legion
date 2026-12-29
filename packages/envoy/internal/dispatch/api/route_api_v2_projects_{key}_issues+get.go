package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerReadsIssueEligibility, store.OwnerReadsIssueInheritance},
		Method:     http.MethodGet, Pattern: "/projects/{key}/issues", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Read:  readNoHistoryNoted(issueContinuationWriteNote),
		Description: "List one project's issues, filtered: the rows GET /api/v2/issues?project={key} answers for the " +
			"same filters. " + issueListText + " " + includedPageLimitText(v2IssueList, projectIssuesV2Query{}) + issueListTotalText + issueListContinuationText +
			" 404 PROJECT_NOT_FOUND for a project that does not exist or that the reader may not see.",
		Handler:  s.listProjectIssuesV2,
		Resource: "issues", Kind: kindCollection, Key: "{key}",
		TimeFields:  v2IssueTimes,
		Query:       projectIssuesV2Query{},
		Shape:       routeShape{Status: http.StatusOK, Response: issueListPageV2{}},
		List:        v2IssueList,
		Authorities: []authorityRule{issuePinnedAuthority, issueUnreadAuthority},
		Refusals:    issueListRefusals(projectMissingRefusal),
	}
})
