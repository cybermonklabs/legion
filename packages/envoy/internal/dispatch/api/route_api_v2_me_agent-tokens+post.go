package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/me/agent-tokens", Auth: authAny, Versions: onlyV2,
		CreatesCredential: true,
		Description: "Mint a personal agent token: scopes is the set the new token holds, defaulting " +
			"to the caller's own scopes intersected with the ten resource scopes, approve and issue-create, never p0. " +
			"A token holds p0 only where the body names it, p0 or issue-create may be held alone, and [] holds none. A blank name is 400 " +
			"AGENT_TOKEN_INPUT. Read alone or with resource scopes mints a read-only token. An unknown scope, or read " +
			"with approve, p0 or issue-create, is 400 TOKEN_SCOPES_INPUT. Except for read, a scope the caller does not " +
			"hold itself, including p0 and issue-create, is 403 OAUTH_SCOPE_REQUIRED. Answers 201 the " +
			"token with its plaintext in token, the one time it is shown, so an Idempotency-Key never keeps the " +
			"answer: a repeat under the key is 409 KEY_COMMITTED and mints no second token. Needs the approve " +
			"scope.",
		Handler:  s.createAgentTokenV2,
		Resource: "agent-tokens", Kind: kindCollection, Key: "{id}",
		Body:              requestBody{Kind: bodyJSON, Type: createAgentTokenInput{}},
		Shape:             routeShape{Status: http.StatusCreated, Response: createAgentTokenResponse{}},
		OAuthScopes:       routeScopeSet{model.ScopeApprove},
		Scope:             scopeSession,
		AnswerHoldsSecret: true,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, tokenScopesInvalidRefusal,
			{Condition: apicode.AgentTokenNameBlank, Code: apicode.AgentTokenInput},
		},
	}
})
