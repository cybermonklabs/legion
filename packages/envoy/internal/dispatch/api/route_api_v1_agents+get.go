package api

import (
	"fmt"
	"net/http"
	"time"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/agents",
	Auth:    authAny,
	Sight:   sightFiltered,
	Description: fmt.Sprintf("Live sessions with roles, capabilities, open asks, and last activity, from "+
		"Dispatch's shared copy of the Envoy listener's session list, at most %d s old. "+
		"The response includes live and unresponsive Envoy sessions. Each row has session_id, title, dir, "+
		"machine_id, roles, capabilities, and last_seen. Rows sort by latest heartbeat first, then by "+
		"session_id. If the listener's session list is still refilling, the route returns 503 ENVOY_REFILLING. "+
		"Retry-After is the listener's value, or %s seconds if it did not send one. If the listener is "+
		"unreachable, the route returns 503 ENVOY_UNAVAILABLE. Dispatch can reuse the refusal for up to %d "+
		"seconds without calling the listener again. Neither refusal is an empty list. Only the sessions the caller sees are listed: none that acted in a private project the caller is not on.",
		wholeDurationUnits(routeRosterTTL, time.Second), envoyRefillingRetryAfter,
		wholeDurationUnits(routeRosterSilenceTTL, time.Second)),
	Handler:   (*server).listAgents,
	Successor: successorIs(http.MethodGet, "/agents"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: []agentResponse{},
		TaggedAtV1: "A page that reads every session polls this list while it is open. Each row carries its " +
			"session's last_seen, which every heartbeat moves, and its last activity and open asks, so a poll " +
			"that names the tag of the list it holds is answered 304 with no body only while no session joined, " +
			"left, or moved one of those.",
	},
})
