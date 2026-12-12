package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/agents",
	Auth:    authAny,
	Description: fmt.Sprintf("Live sessions with roles, capabilities, open asks, and last activity, from "+
		"Dispatch's shared copy of the Envoy listener's session list, at most %d s old. "+
		"The response includes live and unresponsive Envoy sessions. Each row has session_id, title, dir, "+
		"machine_id, roles, capabilities, and last_seen. Rows sort by latest heartbeat first, then by "+
		"session_id. If the listener's session list is still refilling, the route returns 503 ENVOY_REFILLING. "+
		"Retry-After is the listener's value, or %s seconds if it did not send one. If the listener is "+
		"unreachable, the route returns 503 ENVOY_UNAVAILABLE. Dispatch can reuse the refusal for up to %d "+
		"seconds without calling the listener again. Neither refusal is an empty list. "+
		"?id=<session id> and ?role=<role name>, each repeatable, 1 to %d values in all, keep the rows "+
		"of those sessions and of the sessions holding those roles alone, in the list's order; with "+
		"neither, the answer is the whole list. An id that is no session id (as GET /api/v1/agents/known "+
		"takes one), an empty role, or more than %d values is 400 INVALID_QUERY. session is the session "+
		"the request acts for, as on every route, and names no row.",
		wholeDurationUnits(routeRosterTTL, time.Second), envoyRefillingRetryAfter,
		wholeDurationUnits(routeRosterSilenceTTL, time.Second), contracts.KnownSessionsMax,
		contracts.KnownSessionsMax),
	Handler:   (*server).listAgents,
	Successor: successorIs(http.MethodGet, "/agents"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:     routeShape{Status: http.StatusOK, Response: []agentResponse{}, Params: agentsQuery{}},
})
