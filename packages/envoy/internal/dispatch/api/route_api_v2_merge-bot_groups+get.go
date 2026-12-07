package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-bot/groups", Auth: authAny, Versions: onlyV2,
		Resource: "groups", Kind: kindReport, Read: readNoHistory,
		Description: "The groups of ready pull requests the merge bot chose for repo (owner/name, read in lower " +
			"case) at the passes of the merge window on day (YYYY-MM-DD, UTC), oldest first: each group's id, the " +
			"pass's time, the base it is built on, its members in order with their delivery ranks, its size N, the " +
			"failure rate p it read and the sample p was read over, the pull requests it left out with why (a code, " +
			"with the check, the lower pull request or the fact not read where the code names one), and its mode. A " +
			"day with no group is an empty list. To a caller who does not see the project of a pull request's issue, " +
			"its rank names only that it has an issue, and its check is empty. A repo that is no owner/name is 400 " +
			"INVALID_REPOSITORY, a day that is no date 400 INVALID_QUERY, and a Dispatch with no merge bot records " +
			"404 FEATURE_OFF.",
		Handler: s.getMergeBotGroups,
		Query:   mergeBotDayQuery{},
		// FEATURE_OFF's 404 on a Dispatch with no merge bot records, in writeError's plain body.
		Shape:    routeShape{Status: http.StatusOK, Response: mergeBotGroupsV2{}, Also: []routeAnswer{{Status: http.StatusNotFound}}},
		Refusals: mergeBotDayRefusals,
	}
})
