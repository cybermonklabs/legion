package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/me/agent-tokens/{id}", Auth: authAny, Versions: onlyV2,
		Description: "Revoke one of the caller's personal agent tokens, read-only or not. It keeps its first " +
			"revoked_at and stays listed, but authentication then fails with 401 TOKEN_REVOKED. " +
			"Answers 204, including a token already revoked. Needs the person and approve scopes. " +
			"404 AGENT_TOKEN_NOT_FOUND for an id that is no token of the caller's, including another person's token. " +
			"The confirmed box sign-in refusal BROWSER_SIGN_IN_REQUIRED does not apply to revocation.",
		Handler:  s.revokeAgentTokenV2,
		Resource: "agent-tokens", Kind: kindItem, Key: "{id}",
		Shape:       routeShape{Status: http.StatusNoContent},
		OAuthScopes: v2SettlesScope,
		Scope:       scopeSession,
		IDs:         v2TokenIDs(),
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal, agentTokenMissingRefusal},
	}
})
