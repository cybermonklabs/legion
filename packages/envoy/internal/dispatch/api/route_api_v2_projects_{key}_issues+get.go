package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerReadsIssueEligibility, store.OwnerReadsIssueInheritance},
		Method:     http.MethodGet, Pattern: "/projects/{key}/issues", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistoryNoted(core.IssueContinuationWriteNote),
		Description: "List one project's issues, filtered: the rows GET /api/v2/issues?project={key} answers for the " +
			"same filters. " + core.IssueListText + " " + core.IncludedPageLimitText(core.V2IssueList, projectIssuesV2Query{}) + core.IssueListTotalText + core.IssueListContinuationText +
			" 404 PROJECT_NOT_FOUND for a project that does not exist or that the reader may not see.",
		Handler:  (&server{Server: s}).listProjectIssuesV2,
		Resource: "issues", Kind: core.KindCollectionForAPI, Key: "{key}",
		TimeFields:  core.V2IssueTimes,
		Query:       projectIssuesV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.IssueListPageV2{}},
		List:        core.V2IssueList,
		Authorities: []core.AuthorityRuleForAPI{core.IssuePinnedAuthority, core.IssueUnreadAuthority},
		Refusals:    core.IssueListRefusals(core.ProjectMissingRefusal),
	}
})
