package lists

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/issues", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read: core.AnswersAtACut(core.ReadNoHistoryNoted(IssueContinuationWriteNote), IssueListAtACutText(
			"A project that did not exist at that time is answered 404 PROJECT_NOT_FOUND, as one that does not exist, "+
				"where GET /api/v2/issues?project={key} lists nothing.")),
		Description: "List one project's issues, filtered: the rows GET /api/v2/issues?project={key} answers for the " +
			"same filters. " + IssueListText + " " + core.IncludedPageLimitText(V2IssueList, projectIssuesV2Query{}) + IssueListTotalText + IssueListContinuationText +
			" 404 PROJECT_NOT_FOUND for a project that does not exist or that the reader may not see.",
		Handler:  (&Server{Server: s}).listProjectIssuesV2,
		Resource: "issues", Kind: routing.KindCollection, Key: "{key}",
		TimeFields:   V2IssueTimes,
		Query:        projectIssuesV2Query{},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: IssueListPageV2{}},
		List:         V2IssueList,
		Orders:       V2IssueOrders,
		OwnPage:      V2IssueOwnPage,
		Authorities:  []routing.AuthorityRule{IssuePinnedAuthority, IssueUnreadAuthority},
		AbsentFields: IssueListAbsentFields(),
		Refusals:     IssueListRefusals(core.ProjectMissingRefusal, core.FormNotServedAtACutRefusal),
		RefusalForm:  routing.RefusalProblem,
	}
})
