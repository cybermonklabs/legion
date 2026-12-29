package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:     http.MethodPatch,
	Pattern:    "/api/v1/me/agent-tokens/{id}",
	Caller:     callerRule{Kind: callerPersonApprove},
	Sight:      sightOwn,
	OwnerRules: []store.OwnerRule{store.OwnerManagesPersonalTokens},
	Description: "Set the scopes of one of the caller's personal agent tokens {scopes}: the whole set it is to hold, with the mint's refusals, answering the updated token, which keeps its expires_at. A set that names a scope the caller does not hold itself is 403 OAUTH_SCOPE_REQUIRED: only a credential holding p0, settings or issue-create can grant that scope, even to a token that already holds it, since the set sent is the whole set. Each of them can be held alone and can be removed by omitting it; settings writes Dispatch settings. No token changes to or from read only: a set holding read, and any set for a read-only token, is 400 TOKEN_SCOPES_INPUT, since a person makes a new token for that. A token of another person's, one that GET leaves out of this request's list, or none, is 404 NOT_FOUND." +
		" A confirmed box sign-in token gets 403 BROWSER_SIGN_IN_REQUIRED on this route.",
	Handler:                (*server).updateAgentTokenScopes,
	AuthorizeStoredSuccess: (*server).authorizeStoredAgentTokenV1,
	GoingExempt:            goingWriteNoToolYet,
	CreatesCredential:      true,
	Successor:              successorIs(http.MethodPatch, "/me/agent-tokens/{id}"),
	WriteClass:             scopeSession,
	ID:                     &idRoute{Reason: "a personal agent token id"},
	Shape: routeShape{
		Status: http.StatusOK, Response: model.AgentToken{}, Request: updateAgentTokenScopesInput{},
	},
})
