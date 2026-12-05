package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/me/agent-tokens",
	Auth:        authAny,
	Description: "List the caller's personal agent tokens, newest first, with their scopes and visible projects. The token owner's browser sees projects_hidden if the answer omits any project.",
	Handler:     (*server).listAgentTokens,
	Successor:   successorIs(http.MethodGet, "/me/agent-tokens"),
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []model.AgentToken{}},
})
