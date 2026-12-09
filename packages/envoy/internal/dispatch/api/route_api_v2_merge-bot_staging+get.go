package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-bot/staging", Auth: authAny, Versions: onlyV2,
		Resource: "staging", Kind: kindReport, Read: readNoHistory,
		Description: "The merge bot's stagings started on the UTC day, oldest first, with members, pushes, cancellations and departures. " +
			"Unsent pushes have no sent_at or run URL. Issue tests and comment links are empty for unseen projects. " +
			"A day with no staging returns an empty list. A Dispatch with no merge bot records returns 404 FEATURE_OFF.",
		Handler:  s.getMergeBotStaging,
		Query:    mergeBotDayQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: mergeBotStagingsV2{}, Also: []routeAnswer{{Status: http.StatusNotFound}}},
		Refusals: mergeBotDayRefusals,
	}
})
