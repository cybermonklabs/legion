package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
<<<<<<< 05a4f6ee
	OwnerRules: []store.OwnerRule{store.OwnerManagesPersonalTokens},
	Method:     http.MethodGet,
	Pattern:    "/api/v1/me/agent-tokens",
	Auth:       authAny,
	Sight:      sightOwn,
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	Method:  http.MethodGet,
	Pattern: "/api/v1/me/agent-tokens",
	Auth:    authAny,
=======
	Method:  http.MethodGet,
	Pattern: "/api/v1/me/agent-tokens",
	Auth:    authAny,
	Sight:   sightOwn,
>>>>>>> origin/legion/i19-e812
	Description: "List the caller's personal agent tokens, newest first, each with the scopes it holds and its expires_at: a read-only token's scopes hold read." +
		" The response lists metadata and scopes for read-only and writable personal tokens together.",
	Handler:     (*server).listAgentTokens,
	Successor:   successorIs(http.MethodGet, "/me/agent-tokens"),
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []model.AgentToken{}},
})
