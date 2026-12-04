package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPatch, Pattern: "/me/agent-tokens/{id}", Auth: authAny, Versions: onlyV2,
		CreatesCredential: true,
		Description: "Replace the scopes, project list, or both of one of the caller's personal agent tokens " +
			"({scopes?, projects?}). Omit a field to keep its value. With neither field the response is 400 " +
			"TOKEN_SCOPES_INPUT. A read-only token can change its projects but not its scopes. A set that names read " +
			"is always 400 TOKEN_SCOPES_INPUT, and so is any other set for a read-only token once the set's own checks " +
			"pass. A set naming a scope the caller does not hold, even if the token already holds it, is " +
			"403 OAUTH_SCOPE_REQUIRED. Send [] for projects to clear the list. More than 16 distinct project keys " +
			"or a supplied key the caller cannot see is 400 TOKEN_PROJECTS_INPUT. An unseen supplied key gets the same refusal as a nonexistent key. " +
			"A personal token cannot edit a token whose current list includes a project the caller cannot see (400 TOKEN_PROJECTS_INPUT). " +
			"That refusal names no project. Only a key supplied in the request can appear in a project refusal. Answers the token without plaintext. " +
			"Needs the person and approve scopes. 404 AGENT_TOKEN_NOT_FOUND if the caller does not hold the token.",
		Handler:  s.updateAgentTokenV2,
		Resource: "agent-tokens", Kind: kindItem, Key: "{id}",
		Body:        requestBody{Kind: bodyJSON, Type: updateAgentTokenScopesInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: model.AgentToken{}},
		OAuthScopes: v2SettlesScope,
		Scope:       scopeSession,
		IDs:         v2TokenIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, agentTokenMissingRefusal, tokenScopesInvalidRefusal, tokenProjectsInvalidRefusal,
			{Condition: apicode.TokenPatchEmpty, Code: apicode.TokenScopesInput},
		},
	}
})
