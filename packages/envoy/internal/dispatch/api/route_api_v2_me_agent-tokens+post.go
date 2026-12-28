package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method:            http.MethodPost,
		Pattern:           "/me/agent-tokens",
		Caller:            callerRule{Kind: callerPersonApprove},
		Versions:          onlyV2,
		OwnerRules:        []store.OwnerRule{store.OwnerManagesPersonalTokens},
		Sight:             sightOwn,
		CreatesCredential: true,
		Description: "Mint a personal agent token: scopes is the set the new token holds, defaulting " +
			"to the caller's own scopes except p0, settings and issue-create; a browser's default remains person and approve. " +
			"A token holds p0, settings (which writes Dispatch settings) or issue-create only where the body names it, each may be held alone, and [] holds none. A blank name is 400 " +
			"AGENT_TOKEN_INPUT. Read alone or with person mints a read-only token. An unknown scope, approve without " +
			"person, or read with approve, p0, settings or issue-create is 400 TOKEN_SCOPES_INPUT. Except for read, a scope the caller does not " +
			"hold itself, including p0, settings and issue-create, is 403 OAUTH_SCOPE_REQUIRED. projects is the projects the token " +
			"lists, at most 16, each one the caller sees: a list past that, naming a project the caller does not see or " +
			"no project holds, or given to a read-only token is 400 TOKEN_PROJECTS_INPUT, and a restricted member's token " +
			"that lists none is 400 PROJECTS_REQUIRED. expires_at, an RFC 3339 time, is when the " +
			"token stops working: after now and at most 366 days after it by the database's clock, and 400 " +
			"AGENT_TOKEN_INPUT otherwise; with none the token expires 90 days after the mint, and from its expires_at " +
			"on it is refused 401 TOKEN_EXPIRED. Answers 201 the " +
			"token with its plaintext in token, the one time it is shown, so an Idempotency-Key never keeps the " +
			"answer: a repeat under the key is 409 KEY_COMMITTED and mints no second token. Needs the person and " +
			"approve scopes.",
		Handler:  s.createAgentTokenV2,
		Resource: "agent-tokens", Kind: kindCollection, Key: "{id}",
		Body:              requestBody{Kind: bodyJSON, Type: createAgentTokenInput{}},
		Shape:             routeShape{Status: http.StatusCreated, Response: createAgentTokenResponse{}},
		Scope:             scopeSession,
		AnswerHoldsSecret: true,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, tokenScopesInvalidRefusal, tokenProjectsRefusal, tokenProjectsMissing,
			{Condition: apicode.AgentTokenNameBlank, Code: apicode.AgentTokenInput},
			{Condition: apicode.AgentTokenExpiryOutOfBounds, Code: apicode.AgentTokenInput},
		},
	}
})
