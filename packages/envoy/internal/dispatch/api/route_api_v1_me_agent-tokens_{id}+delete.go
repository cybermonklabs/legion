package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodDelete,
	Pattern: "/api/v1/me/agent-tokens/{id}",
	Auth:    authAny,
	Description: "Revoke a personal agent token, read-only or not; a revoked token answers 401 TOKEN_REVOKED." +
		" An invalid token id is 400 TOKEN_ID_INPUT." +
		" A token that does not exist or belongs to a different person returns 404 NOT_FOUND. The " +
		"BROWSER_SIGN_IN_REQUIRED refusal for a confirmed box sign-in token does not apply to revocation.",
	Handler:     (*server).revokeAgentToken,
	Successor:   successorIs(http.MethodDelete, "/me/agent-tokens/{id}"),
	WriteClass:  scopeSession,
	ID:          &idRoute{Reason: "a personal agent token id"},
	OAuthScopes: routeScopeSet{model.ScopePerson, model.ScopeApprove},
	// The revoke of a personal token is the one change of a token an approve-only token makes:
	// the mint and the change of one are left out, since a token they made or widened would be an
	// approve credential written to the box the session runs on.
	ApproveOnly: true,
	Shape:       routeShape{Status: http.StatusNoContent},
})
