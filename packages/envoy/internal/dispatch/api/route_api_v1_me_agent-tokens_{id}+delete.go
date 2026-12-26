package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	OwnerRules: []store.OwnerRule{store.OwnerManagesPersonalTokens},
	Method:     http.MethodDelete,
	Pattern:    "/api/v1/me/agent-tokens/{id}",
	Auth:       authAny,
	Sight:      sightOwn,
	Description: "Revoke a personal agent token, read-only or not; a revoked token answers 401 TOKEN_REVOKED." +
		" A token that does not exist or belongs to a different person returns 404 NOT_FOUND. The " +
		"BROWSER_SIGN_IN_REQUIRED refusal for a confirmed box sign-in token does not apply to revocation.",
	Handler:     (*server).revokeAgentToken,
	Successor:   successorIs(http.MethodDelete, "/me/agent-tokens/{id}"),
	WriteClass:  scopeSession,
	ID:          &idRoute{Reason: "a personal agent token id"},
	OAuthScopes: routeScopeSet{model.ScopePerson, model.ScopeApprove},
	ApproveOnly: true,
	Shape:       routeShape{Status: http.StatusNoContent},
})
