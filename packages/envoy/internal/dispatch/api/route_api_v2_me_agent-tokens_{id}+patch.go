package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPatch, Pattern: "/me/agent-tokens/{id}", Caller: callerRule{Kind: callerPersonApprove}, Versions: onlyV2,
		Sight:             sightOwn,
		OwnerRules:        []store.OwnerRule{store.OwnerManagesPersonalTokens},
		CreatesCredential: true,
		Description: "Set the scopes of one of the caller's personal agent tokens: the whole set it is to " +
			"hold, with the mint's refusals. A set that names read is always 400 TOKEN_SCOPES_INPUT, and so is any " +
			"other set for a read-only token once the set's own checks pass (a scope the caller does not hold is the " +
			"403 below first); mint a new token instead. A set that names a scope the caller does not hold itself is 403 " +
			"OAUTH_SCOPE_REQUIRED: only a credential holding p0, settings or issue-create can grant that scope, even to a token " +
			"that already holds it, since the set sent is the whole set. Each of them may be held alone or removed by omission; settings writes Dispatch settings. Answers the token, with no plaintext; it keeps its " +
			"expires_at. Needs the person and " +
			"approve scopes. " +
			"404 AGENT_TOKEN_NOT_FOUND for an id that is no token of the caller's, another person's and one that GET leaves out of this request's list among them.",
		Handler:                s.updateAgentTokenV2,
		AuthorizeStoredSuccess: s.authorizeStoredAgentTokenV2,
		Resource:               "agent-tokens", Kind: kindItem, Key: "{id}",
		Body:     requestBody{Kind: bodyJSON, Type: updateAgentTokenScopesInput{}},
		Shape:    routeShape{Status: http.StatusOK, Response: model.AgentToken{}},
		Scope:    scopeSession,
		IDs:      v2TokenIDs(),
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, agentTokenMissingRefusal, tokenScopesInvalidRefusal},
	}
})
