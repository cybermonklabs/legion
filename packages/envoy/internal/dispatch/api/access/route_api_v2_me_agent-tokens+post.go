package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/me/agent-tokens", Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Versions: routing.OnlyV2,
		Sight:             routing.SightOwn,
		OwnerRules:        []ownerrule.Rule{store.OwnerManagesPersonalTokens},
		CreatesCredential: true,
		Description: "Mint a personal agent token: scopes is the set the new token holds, defaulting " +
			"to the caller's own scopes except p0, settings and issue-create; a browser's default remains person and approve. " +
			"A token holds p0, settings (which writes Dispatch settings) or issue-create only where the body names it, each may be held alone, and [] holds none. A blank name is 400 " +
			"AGENT_TOKEN_INPUT. Read alone or with person mints a read-only token. An unknown scope, approve without " +
			"person, or read with approve, p0, settings or issue-create is 400 TOKEN_SCOPES_INPUT. Except for read, a scope the caller does not " +
			"hold itself, including p0, settings and issue-create, is 403 OAUTH_SCOPE_REQUIRED. The token form in " +
			"Settings labels read \"Read only\", p0 \"Set P0\", settings \"Change settings\" and issue-create " +
			"\"Create issues\", and offers p0, settings and issue-create only when GET /api/v2/me names the scope. " +
			"projects is the projects the token " +
			"lists, at most 16, each one the caller sees: a list past that, naming a project the caller does not see or " +
			"no project holds, or given to a read-only token is 400 TOKEN_PROJECTS_INPUT, and one that lists none is " +
			"400 PROJECTS_REQUIRED for a restricted member, and for a personal token that lists projects itself and asks for a writing one. expires_at, an RFC 3339 time, is when the " +
			"token stops working: after now and at most 366 days after it by the database's clock, and 400 " +
			"AGENT_TOKEN_INPUT otherwise; with none the token expires 90 days after the mint, and from its expires_at " +
			"on it is refused 401 TOKEN_EXPIRED. Answers 201 the " +
			"token with its plaintext in token, the one time it is shown, so an Idempotency-Key never keeps the " +
			"answer: a repeat under the key is 409 KEY_COMMITTED and mints no second token. Needs the person and " +
			"approve scopes.",
		Handler:  (&Server{Server: s}).createAgentTokenV2,
		Resource: "agent-tokens", Kind: routing.KindCollection, Key: "{id}",
		Body:              routing.RequestBody{Kind: routing.BodyJSON, Type: createAgentTokenInput{}},
		Shape:             core.RouteShape{Status: http.StatusCreated, Response: CreateAgentTokenResponse{}},
		Scope:             routing.ScopeSession,
		AnswerHoldsSecret: true,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, tokenScopesInvalidRefusal, tokenProjectsRefusal, tokenProjectsMissing,
			{Condition: apicode.AgentTokenNameBlank, Code: apicode.AgentTokenInput},
			{Condition: apicode.TokenScopeNotHeld, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.AgentTokenExpiryOutOfBounds, Code: apicode.AgentTokenInput},
		},
		Going:       goingapi.Declared{Own: goingapi.OwnAccess},
		RefusalForm: routing.RefusalProblem,
	}
})
