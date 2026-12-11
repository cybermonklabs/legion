package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/me/agent-tokens",
	Auth:    authAny,
	Description: "List the caller's personal agent tokens, newest first, each with the scopes it holds: a read-only token's scopes hold read. " +
		"Each token also carries projects, the projects of its list that the caller sees. " +
		"The token owner's browser sees projects_hidden if the answer omits any project. " +
		"The response lists metadata and scopes for read-only and writable personal tokens together.",
	Handler:     (*server).listAgentTokens,
	Successor:   successorIs(http.MethodGet, "/me/agent-tokens"),
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []model.AgentToken{}},
})
