package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/me/agent-tokens", Auth: authAny, Versions: onlyV2,
		CreatesCredential: true,
		Description: "Mint a personal agent token from {name, scopes?}. scopes is the whole set the new token holds. " +
			"It defaults to the caller's scopes except p0 and issue-create; a browser's default remains person and approve. " +
			"A token holds p0 or issue-create only where the body names it, and either may be its only scope. " +
			"[] mints a token holding no scopes. A blank name is 400 AGENT_TOKEN_INPUT. " +
			"The known scopes are person, approve, p0, issue-create and read. An unknown scope, approve without person, or read " +
			"with approve, p0 or issue-create is 400 TOKEN_SCOPES_INPUT. Except for read, a scope the caller does not hold, " +
			"p0 and issue-create among them, is 403 OAUTH_SCOPE_REQUIRED. read alone or with person mints a read-only token, stored in agent_read_tokens. " +
			"A build without that table's support answers the token 401. Read-only tokens may call GET routes " +
			"classed as reads and marked caller-introspection routes. Every other route refuses them with " +
			"403 READ_ONLY_TOKEN. Settings labels read as \"Read only\" and offers \"Set P0\" after GET /api/v2/me " +
			"returns p0. A confirmed box sign-in token is refused with 403 BROWSER_SIGN_IN_REQUIRED. " +
			"Answers 201 with the plaintext in token, the one time it is shown. An Idempotency-Key never keeps " +
			"that answer. A repeat under the key is 409 KEY_COMMITTED and mints no second token. " +
			"Needs the person and approve scopes.",
		Handler:  s.createAgentTokenV2,
		Resource: "agent-tokens", Kind: kindCollection, Key: "{id}",
		Body:              requestBody{Kind: bodyJSON, Type: createAgentTokenInput{}},
		Shape:             routeShape{Status: http.StatusCreated, Response: createAgentTokenResponse{}},
		OAuthScopes:       v2SettlesScope,
		Scope:             scopeSession,
		AnswerHoldsSecret: true,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, tokenScopesInvalidRefusal,
			{Condition: apicode.AgentTokenNameBlank, Code: apicode.AgentTokenInput},
		},
	}
})
