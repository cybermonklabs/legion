package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/agents",
	Auth:        authAny,
	Description: "Live sessions with roles, capabilities, open asks, and last activity, from Dispatch's copy of the Envoy listener's session list, at most 5 s old.",
	Handler:     (*server).listAgents,
	Successor:   successorIs(http.MethodGet, "/agents"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: []agentResponse{},
		TaggedAtV1: "A page that reads every session polls this list while it is open. Each row carries its " +
			"session's last_seen, which every heartbeat moves, and its last activity and open asks, so a poll " +
			"that names the tag of the list it holds is answered 304 with no body only while no session joined, " +
			"left, or moved one of those (dispatch://INFRA-8052, R1).",
	},
})
