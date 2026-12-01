package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPatch,
	Pattern:     "/api/v1/me/agent-tokens/{id}",
	Auth:        authAny,
	Description: "Replace the scopes, project list, or both of one of the caller's personal agent tokens {scopes?, projects?}, with the mint's scope and list refusals. With neither field the response is 400 TOKEN_SCOPES_INPUT. A read-only token can change its projects but not its scopes. A token that writes cannot add read. Both scope changes are 400 TOKEN_SCOPES_INPUT. A personal token's edit of a token whose list, as it stands before the edit or as the edit leaves it, names a project the calling token does not see is 400 TOKEN_PROJECTS_INPUT, naming no project. A token of another person's, or none, is 404 NOT_FOUND.",
	Handler:     (*server).updateAgentToken,
	Successor:   successorIs(http.MethodPatch, "/me/agent-tokens/{id}"),
	WriteClass:  scopeSession,
	ID:          &idRoute{Reason: "a personal agent token id"},
	OAuthScopes: routeScopeSet{model.ScopePerson, model.ScopeApprove},
	Shape: routeShape{
		Status: http.StatusOK, Response: model.AgentToken{}, Request: updateAgentTokenScopesInput{},
	},
})
