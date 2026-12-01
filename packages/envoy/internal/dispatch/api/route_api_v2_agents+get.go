package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/agents", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/agents"),
		Description: "The sessions of Dispatch's copy of the Envoy listener's session list, at most 5 s old: each " +
			"session as the listener describes it (its state, live or unresponsive" +
			"), with open_asks, the open asks it asked on open issues and on documents, and " +
			"last_activity, the time of its newest event, null for none. A log on the session id: the sessions in the order " +
			"of their session id, in byte order, which is the route's one order (no heartbeat orders it). " +
			"Position: after=<session id> keeps the sessions whose id sorts after it, and total counts the sessions that " +
			"position selects. An after names no session in particular: an id that has left the list, or that never was in " +
			"it, is a position all the same, and an empty after keeps every session. A reader that pages the whole list " +
			"sends after with the last session id it holds and offset=0 until a page comes back short: a session that " +
			"joins or leaves the list before the position moves no session of the next page, which a read by offset alone " +
			"cannot promise. limit 1 to 200 (default 50) and offset. 503 ENVOY_UNAVAILABLE where " +
			"Dispatch has no listener configured, 503 ENVOY_REFILLING with a Retry-After while the listener refills " +
			"its list, and 503 for as long as the listener has not answered.",
		Handler:  s.listAgentsV2,
		Resource: "agents", Kind: kindCollection, Key: "{session_id}",
		Query:    agentsV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[agentResponse]{}},
		Refusals: listRefusals(envoyListenerRefusals()...),
	}
})
