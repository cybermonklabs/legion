package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/agents",
	Auth:        authAny,
	Description: fmt.Sprintf("Live sessions with roles, capabilities, open asks, and last activity, from Dispatch's copy of the Envoy listener's session list, at most 5 s old. ?id=<session id> and ?role=<role name>, each repeatable, 1 to %d values in all, keep the rows of those sessions and of the sessions holding those roles alone, in the list's order; with neither, the answer is the whole list. An id that is no session id (as GET /api/v1/agents/known takes one), an empty role, or more than %d values is 400 INVALID_QUERY. session is the session the request acts for, as on every route, and names no row.", contracts.KnownSessionsMax, contracts.KnownSessionsMax),
	Handler:     (*server).listAgents,
	Successor:   successorIs(http.MethodGet, "/agents"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []agentResponse{}, Params: agentsQuery{}},
})
