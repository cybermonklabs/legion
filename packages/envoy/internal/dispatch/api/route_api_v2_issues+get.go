package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerReadsIssueEligibility, store.OwnerReadsIssueInheritance},
		Method:     http.MethodGet, Pattern: "/issues", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightFiltered,
		Read:  readNoHistoryNoted(issueContinuationWriteNote),
		Description: "List the issues, filtered. project=<key>, repeatable, keeps those projects' " +
			"issues, with no default project; GET /api/v2/projects/{key}/issues lists one project's. ref=<KEY or " +
			"owner/repo#n> keeps the issue a key names, or the issues linked to that GitHub issue or pull request (an " +
			"issue imported from it, or one a link names), none where nothing is; any other ref is 400 " +
			"INVALID_ISSUE_REF. " + issueListText + " " + includedPageLimitText(v2IssueList, issueListV2Query{}) + issueListTotalText + issueListContinuationText,
		Handler:  s.listIssuesV2,
		Resource: "issues", Kind: kindCollection, Key: "{key}",
		TimeFields: v2IssueTimes, CrossProject: true,
		Query:       issueListV2Query{},
		Shape:       routeShape{Status: http.StatusOK, Response: issueListPageV2{}},
		List:        v2IssueList,
		Authorities: []authorityRule{issuePinnedAuthority, issueUnreadAuthority},
		Refusals:    issueListRefusals(issueRefInvalidRefusal),
	}
})
