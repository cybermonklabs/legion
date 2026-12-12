package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPatch,
	Pattern: "/api/v1/me/agent-tokens/{id}",
	Auth:    authAny,
	Description: "Set the scopes of one of the caller's personal agent tokens {scopes}: the whole set it is to hold, with the mint's refusals, answering the updated token. " +
		"The update may instead name the token's project list, or name both {scopes?, projects?}: projects is the whole list it is to hold, with the mint's list refusals, " +
		"and a field the update leaves out keeps its value. " +
		"An update naming neither is 400 TOKEN_SCOPES_INPUT, since scopes is required: it is the whole set the token is to hold, unless the update names projects. " +
		"A set that names a scope the caller does not hold itself is 403 OAUTH_SCOPE_REQUIRED: only a credential holding p0 or issue-create can grant that scope, even to a token that already holds it, since the set sent is the whole set. " +
		"Either scope can be held alone and can be removed by omitting it. " +
		"No token changes to or from read only: a set holding read, and any set for a read-only token, is 400 TOKEN_SCOPES_INPUT, since a person makes a new token for that, " +
		"though a read-only token can change its project list. " +
		"A personal token cannot edit a token whose current list includes a project the caller cannot see (400 TOKEN_PROJECTS_INPUT), and that refusal names no project. " +
		"A supplied key the caller cannot see gets the same refusal as a nonexistent key, and only a key supplied in the request can appear in a project refusal. " +
		"An invalid token id is 400 TOKEN_ID_INPUT. " +
		"A token of another person's, or none, is 404 NOT_FOUND. " +
		"A confirmed box sign-in token gets 403 BROWSER_SIGN_IN_REQUIRED on this route.",
	Handler:           (*server).updateAgentToken,
	CreatesCredential: true,
	Successor:         successorIs(http.MethodPatch, "/me/agent-tokens/{id}"),
	WriteClass:        scopeSession,
	ID:                &idRoute{Reason: "a personal agent token id"},
	OAuthScopes:       routeScopeSet{model.ScopePerson, model.ScopeApprove},
	Shape: routeShape{
		Status: http.StatusOK, Response: model.AgentToken{}, Request: updateAgentTokenScopesInput{},
	},
})
