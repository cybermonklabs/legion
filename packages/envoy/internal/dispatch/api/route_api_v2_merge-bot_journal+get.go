package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-bot/journal", Auth: authAny, Versions: onlyV2,
		Resource: "journal", Kind: kindReport, Read: readNoHistory,
		Description: "The merge bot's queue intents and confirmations for repo and UTC day, oldest first. Unconfirmed intents have a null confirmed_at. A Dispatch without merge bot records returns 404 FEATURE_OFF.",
		Handler:     s.getMergeBotJournal,
		Query:       mergeBotDayQuery{},
		Shape:       routeShape{Status: http.StatusOK, Response: mergeBotJournalV2{}, Also: []routeAnswer{{Status: http.StatusNotFound}}},
		Refusals:    mergeBotDayRefusals,
	}
})
