package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightFilteredForAPI,
		Read:  core.ReadNoHistoryNoted(core.IssueContinuationWriteNote),
		Description: "List the issues, filtered. project=<key>, repeatable, keeps those projects' " +
			"issues, with no default project; GET /api/v2/projects/{key}/issues lists one project's. ref=<KEY or " +
			"owner/repo#n> keeps the issue a key names, or the issues linked to that GitHub issue or pull request (an " +
			"issue imported from it, or one a link names), none where nothing is; any other ref is 400 " +
			"INVALID_ISSUE_REF. " + core.IssueListText + " " + core.IncludedPageLimitText(core.V2IssueList, issueListV2Query{}) + core.IssueListTotalText + core.IssueListContinuationText,
		Handler:  (&Server{Server: s}).listIssuesV2,
		Resource: "issues", Kind: core.KindCollectionForAPI, Key: "{key}",
		TimeFields: core.V2IssueTimes, CrossProject: true,
		Query:       issueListV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.IssueListPageV2{}},
		List:        core.V2IssueList,
		Authorities: []core.AuthorityRuleForAPI{core.IssuePinnedAuthority, core.IssueUnreadAuthority},
		Refusals:    core.IssueListRefusals(issueRefInvalidRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
