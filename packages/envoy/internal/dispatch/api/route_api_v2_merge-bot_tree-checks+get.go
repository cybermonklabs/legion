package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-bot/tree-checks", Auth: authAny, Versions: onlyV2,
		Resource: "tree-checks", Kind: kindReport, Read: readNoHistory,
		Description: "The merge bot's tree checks intended on the UTC day, oldest first, including unfinished checks. " +
			"Each row gives its head, public bound members, staging, verdict, state, check run, CI run, sends and times. " +
			"A day with no tree check returns an empty list. A Dispatch with no merge bot records returns 404 FEATURE_OFF.",
		Handler:  s.getMergeBotTreeChecks,
		Query:    mergeBotDayQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: mergeBotTreeChecksV2{}, Also: []routeAnswer{{Status: http.StatusNotFound}}},
		Refusals: mergeBotDayRefusals,
	}
})
