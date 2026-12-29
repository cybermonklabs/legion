package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:     http.MethodGet,
	Pattern:    "/api/v1/me/agent-tokens",
	Caller:     callerRule{Kind: callerPerson},
	Sight:      sightOwn,
	OwnerRules: []store.OwnerRule{store.OwnerManagesPersonalTokens},
	Description: "List the caller's personal agent tokens, newest first, each with the scopes it holds and its expires_at: a read-only token's scopes hold read." +
		" The response lists metadata and scopes for read-only and writable personal tokens together. A request made with a token leaves out each other token that lists a project the request may not see.",
	Handler:   (*server).listAgentTokens,
	Successor: successorIs(http.MethodGet, "/me/agent-tokens"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:     routeShape{Status: http.StatusOK, Response: []model.AgentToken{}},
})
