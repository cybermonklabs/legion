package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/issues", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.ReadNoHistoryNoted(core.IssueContinuationWriteNote),
		Description: "List one project's issues, filtered: the rows GET /api/v2/issues?project={key} answers for the " +
			"same filters. " + core.IssueListText + " " + core.IncludedPageLimitText(core.V2IssueList, projectIssuesV2Query{}) + core.IssueListTotalText + core.IssueListContinuationText +
			" 404 PROJECT_NOT_FOUND for a project that does not exist or that the reader may not see.",
		Handler:  (&Server{Server: s}).listProjectIssuesV2,
		Resource: "issues", Kind: routing.KindCollection, Key: "{key}",
		TimeFields:  core.V2IssueTimes,
		Query:       projectIssuesV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.IssueListPageV2{}},
		List:        core.V2IssueList,
		Authorities: []routing.AuthorityRule{core.IssuePinnedAuthority, core.IssueUnreadAuthority},
		Refusals:    core.IssueListRefusals(core.ProjectMissingRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
