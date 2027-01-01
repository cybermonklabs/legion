package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownerrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/me/agent-tokens/{id}", Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Versions: routing.OnlyV2,
		Sight:             routing.SightOwn,
		OwnerRules:        []ownerrule.Rule{store.OwnerManagesPersonalTokens},
		CreatesCredential: true,
		Description: "Set the scopes of one of the caller's personal agent tokens: the whole set it is to " +
			"hold, with the mint's refusals. A set that names read is always 400 TOKEN_SCOPES_INPUT, and so is any " +
			"other set for a read-only token once the set's own checks pass (a scope the caller does not hold is the " +
			"403 below first); mint a new token instead. A set that names a scope the caller does not hold itself is 403 " +
			"OAUTH_SCOPE_REQUIRED: only a credential holding p0, settings or issue-create can grant that scope, even to a token " +
			"that already holds it, since the set sent is the whole set. A personal token that lists projects gives a token " +
			"that lists none no scope that the token does not hold already: 400 PROJECTS_REQUIRED, and it can still take scopes away. Each of them may be held alone or removed by omission; settings writes Dispatch settings. Answers the token, with no plaintext; it keeps its " +
			"expires_at. Needs the person and " +
			"approve scopes. " +
			"404 AGENT_TOKEN_NOT_FOUND for an id that is no token of the caller's, another person's and one that GET leaves out of this request's list among them.",
		Handler:                (&Server{Server: s}).updateAgentTokenV2,
		AuthorizeStoredSuccess: (&Server{Server: s}).authorizeStoredAgentTokenV2,
		Resource:               "agent-tokens", Kind: routing.KindItem, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: updateAgentTokenScopesInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.AgentToken{}},
		Scope: routing.ScopeSession,
		IDs:   v2TokenIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, agentTokenMissingRefusal, tokenScopesInvalidRefusal, tokenProjectsMissing,
			{Condition: apicode.TokenScopeNotHeld, Code: apicode.OAuthScopeRequired},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
