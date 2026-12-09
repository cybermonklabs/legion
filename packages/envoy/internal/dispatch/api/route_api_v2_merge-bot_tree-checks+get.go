package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-bot/tree-checks", Auth: authAny, Versions: onlyV2,
		Resource: "tree-checks", Kind: kindReport, Read: readNoHistory,
		Description: "The merge bot tree-check records for repo on day. This read is not implemented and returns 501.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			if !s.requireAuthenticated(w, r) {
				return
			}
			WriteJSON(w, http.StatusNotImplemented, errorBody{Code: "NOT_IMPLEMENTED", Error: "not implemented"})
		},
		Query: mergeBotDayQuery{},
		Shape: routeShape{Status: http.StatusNotImplemented, Response: errorBody{}},
	}
})
