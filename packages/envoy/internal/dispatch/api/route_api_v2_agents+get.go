package api

import (
	"net/http"
)

const (
	agentsOrderHeader      = "Dispatch-Agents-Order"
	agentsOrderBySessionID = "session_id"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/agents", Auth: authAny, Versions: onlyV2,
		Sight: sightUntilPrivate,
		Read:  declaredRead("GET /api/v1/agents"),
		Description: "The sessions of Dispatch's copy of the Envoy listener's session list, at most 5 s old: each " +
			"session the caller may read. " + agentRosterScope + " Each session as the listener describes it " +
			"(live or unresponsive), with open_asks, the open asks it asked on open issues and on documents, and " +
			"last_activity, the time of its newest event, null for none. Ordered by session_id in byte order. " +
			"after keeps the visible sessions whose id sorts after it, and before keeps those whose id sorts " +
			"before it. Both positions are exclusive. An empty position is ignored, and the position need not " +
			"name a current session. total counts the sessions that both positions select before limit and offset " +
			"are applied. To read the whole list, send after with the last session id and offset=0 until a page " +
			"comes back short. A session that joins or leaves before that position does not move the next page. " +
			"limit 1 to 200 (default 50) and offset. 503 ENVOY_UNAVAILABLE where " +
			"Dispatch has no listener configured, 503 ENVOY_REFILLING with a Retry-After while the listener refills " +
			"its list, and 503 for as long as the listener has not answered.",
		Handler:  s.listAgentsV2,
		Resource: "agents", Kind: kindLog, Key: "{session_id}", Position: agentsPosition,
		Query:    agentsV2Query{},
		Shape: routeShape{
			Status: http.StatusOK, Response: page[agentResponse]{},
			Headers: map[string]string{
				agentsOrderHeader: "The value " + agentsOrderBySessionID + " identifies pages ordered by session ID with after and before positions.",
			},
		},
		Refusals: listRefusals(envoyListenerRefusals()...),
	}
})
