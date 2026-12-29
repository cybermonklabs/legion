package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:     http.MethodDelete,
	Pattern:    "/api/v1/me/agent-tokens/{id}",
	Caller:     callerRule{Kind: callerPersonApprove},
	Sight:      sightOwn,
	OwnerRules: []store.OwnerRule{store.OwnerManagesPersonalTokens},
	Description: "Revoke a personal agent token, read-only or not; a revoked token answers 401 TOKEN_REVOKED." +
		" A token that does not exist, belongs to a different person or is one that GET leaves out of this request's list returns 404 NOT_FOUND. The " +
		"BROWSER_SIGN_IN_REQUIRED refusal for a confirmed box sign-in token does not apply to revocation.",
	Handler:     (*server).revokeAgentToken,
	GoingExempt: goingWriteNoToolYet,
	Successor:   successorIs(http.MethodDelete, "/me/agent-tokens/{id}"),
	WriteClass:  scopeSession,
	ID:          &idRoute{Reason: "a personal agent token id"},
	ApproveOnly: true,
	Shape:       routeShape{Status: http.StatusNoContent},
})
