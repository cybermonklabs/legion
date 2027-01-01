package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightFilteredForAPI,
		Read:  core.AnswersAtACut(core.ReadNoHistoryNoted(IssueContinuationWriteNote), IssueListAtACutText+issueRefAtACutText),
		Description: "List the issues, filtered. project=<key>, repeatable, keeps those projects' " +
			"issues, with no default project; GET /api/v2/projects/{key}/issues lists one project's. ref=<KEY or " +
			"owner/repo#n> keeps the issue a key names, or the issues linked to that GitHub issue or pull request (an " +
			"issue imported from it, or one a link names), none where nothing is; any other ref is 400 " +
			"INVALID_ISSUE_REF. " + IssueListText + " " + core.IncludedPageLimitText(V2IssueList, issueListV2Query{}) + IssueListTotalText + IssueListContinuationText,
		Handler:  (&Server{Server: s}).listIssuesV2,
		Resource: "issues", Kind: core.KindCollectionForAPI, Key: "{key}",
		TimeFields: V2IssueTimes, CrossProject: true,
		Query:        issueListV2Query{},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: IssueListPageV2{}},
		List:         V2IssueList,
		Orders:       V2IssueOrders,
		OwnPage:      V2IssueOwnPage,
		Authorities:  []core.AuthorityRuleForAPI{IssuePinnedAuthority, IssueUnreadAuthority},
		AbsentFields: IssueListAbsentFields(),
		Refusals:     IssueListRefusals(issueRefInvalidRefusal, core.FormNotServedAtACutRefusal),
		RefusalForm:  core.RefusalProblem,
	}
})
