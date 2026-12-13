package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-bot/groups", Auth: authAny, Versions: onlyV2,
		Resource: "groups", Kind: kindReport, Read: readNoHistory,
		Description: "The groups the merge bot chose for repo (owner/name, read in lower case) on day (YYYY-MM-DD, UTC), oldest first. " +
			"Each group gives its id, pass time, base, ordered members and delivery ranks. " +
			"Its fixed maximum size N comes from DISPATCH_MERGE_BOT_GROUP_SIZES at that pass. " +
			"Each group also gives its mode and each omitted pull request's reason code. " +
			"A reason can name the check, lower pull request or unread fact. A day with no group returns an empty list. " +
			"The report is answered only to a credential that may read every project, then only for a repository visible to that credential. " +
			"Other callers get 404 NOT_FOUND before any stored report read, with a complete-reader refusal independent of the requested repository. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY. A day that is not a date returns 400 INVALID_QUERY. " +
			"A Dispatch with no merge bot records returns 404 FEATURE_OFF. " +
			"This route reads stored groups and makes no GitHub request.",
		Handler: s.getMergeBotGroups,
		Query:   mergeBotDayQuery{},
		// Both an unavailable feature and a refused reader answer in writeError's plain body.
		Shape:    routeShape{Status: http.StatusOK, Response: mergeBotGroupsV2{}, Also: []routeAnswer{{Status: http.StatusNotFound}}},
		Refusals: mergeBotDayRefusals,
	}
})
