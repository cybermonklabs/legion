package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPatch,
	Pattern: "/api/v1/me/agent-tokens/{id}",
	Auth:    authAny,
	Description: "Replace the scopes, project list, or both of one of the caller's personal agent tokens {scopes?, projects?}, with the mint's scope and list refusals. " +
		"With neither field the response is 400 TOKEN_SCOPES_INPUT. A read-only token can change its projects but not its scopes. " +
		"A token that writes cannot add read. Both scope changes are 400 TOKEN_SCOPES_INPUT. " +
		"A personal token cannot edit a token whose current list includes a project the caller cannot see (400 TOKEN_PROJECTS_INPUT). " +
		"That refusal names no project. A supplied key the caller cannot see gets the same refusal as a nonexistent key. " +
		"Only a key supplied in the request can appear in a project refusal. A token of another person's, or none, is 404 NOT_FOUND.",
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
