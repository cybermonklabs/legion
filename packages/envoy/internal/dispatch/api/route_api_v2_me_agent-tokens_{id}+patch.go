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
		Description: "Set the scopes of one of the caller's personal agent tokens: the whole set it is to " +
			"hold, with the mint's refusals. The update may instead name the token's project list, or name both " +
			"({scopes?, projects?}): projects is the whole list it is to hold, with the mint's list refusals, so more than " +
			"16 distinct project keys or a supplied key the caller cannot see is 400 TOKEN_PROJECTS_INPUT, and an unseen " +
			"supplied key gets the same refusal as a nonexistent key. Send [] for projects to clear the list. A field the " +
			"update leaves out keeps its value, and an update naming neither is 400 TOKEN_SCOPES_INPUT, since scopes is " +
			"required: it is the whole set the token is to hold, unless the update names projects. A set that names read is always 400 TOKEN_SCOPES_INPUT, and so is any " +
			"other set for a read-only token once the set's own checks pass (a scope the caller does not hold is the " +
			"403 below first); mint a new token instead, though a read-only token can change its project list. " +
			"A set that names a scope the caller does not hold itself is 403 " +
			"OAUTH_SCOPE_REQUIRED: only a credential holding p0 or issue-create can grant that scope, even to a token " +
			"that already holds it, since the set sent is the whole set. Either scope may be held alone or removed by omission. " +
			"A personal token cannot edit a token whose current list includes a project the caller cannot see " +
			"(400 TOKEN_PROJECTS_INPUT), and that refusal names no project; " +
			"only a key supplied in the request can appear in a project refusal. Answers the token, with no plaintext. Needs the person and " +
			"approve scopes. " +
			"404 AGENT_TOKEN_NOT_FOUND for an id that is no token of the caller's, another person's among them.",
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
