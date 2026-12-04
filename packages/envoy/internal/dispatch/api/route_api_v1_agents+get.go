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
	Description: fmt.Sprintf("Live sessions with roles, capabilities, open asks, and last activity, from Dispatch's copy of the Envoy listener's session list, at most %d s old.",
		wholeDurationUnits(routeRosterTTL, time.Second)) +
		" The response includes live and unresponsive Envoy sessions. Each row has session_id, title, dir, " +
		"machine_id, roles, capabilities, and last_seen. Rows sort by latest heartbeat first, then by " +
		fmt.Sprintf("session_id. Dispatch uses its shared copy of the listener's list, which is at most %d seconds old. If "+
			"the listener's session list is still refilling, the route returns 503 ENVOY_REFILLING. Retry-After "+
			"is the listener's value, or %s seconds if it did not send one. If the listener is unreachable, the "+
			"route returns 503 ENVOY_UNAVAILABLE. Dispatch can reuse the refusal for up to %d seconds without ",
			wholeDurationUnits(routeRosterTTL, time.Second), envoyRefillingRetryAfter, wholeDurationUnits(routeRosterSilenceTTL, time.Second)) +
		"calling the listener again. Neither refusal is an empty list.",
	Handler:   (*server).listAgents,
	Successor: successorIs(http.MethodGet, "/agents"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:     routeShape{Status: http.StatusOK, Response: []agentResponse{}},
})
