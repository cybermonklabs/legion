package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/me/agent-tokens",
	Auth:    authAny,
	Sight:   sightOwn,
	Description: "Mint a personal agent token {name, scopes?, expires_at?}: scopes is the set the new token holds, defaulting to the caller's own scopes except p0, settings and issue-create. A browser's default remains person and approve. A token holds p0, settings (which writes Dispatch settings) or issue-create only where the body names it, and each can be held alone. A set holding read mints a read-only token: read alone or beside person. Dispatch serves it only on routes classed as reads and caller-introspection routes, refusing every other route with 403 READ_ONLY_TOKEN. An unknown scope, approve without person, or read beside approve, p0, settings or issue-create is 400 TOKEN_SCOPES_INPUT. Except for read, a scope the caller does not hold is 403 OAUTH_SCOPE_REQUIRED, including when it names settings or issue-create. expires_at, an RFC 3339 time, is when the token stops working: after now and at most 366 days after it by the database's clock, and 400 AGENT_TOKEN_INPUT otherwise; with none the token expires 90 days after the mint. From its expires_at on, the token is refused 401 TOKEN_EXPIRED. The answer is the one time the token's plaintext is shown." +
		" Read-only tokens are stored in agent_read_tokens, so a build without that table returns 401 for them. Settings labels read as \"Read only\", p0 as \"Set P0\", settings as \"Change settings\", and issue-create as \"Create issues\". It offers p0, settings and issue-create only after GET /api/v1/whoami names the corresponding scope. A confirmed box sign-in token gets 403 BROWSER_SIGN_IN_REQUIRED on this route.",
	Handler:           (*server).createAgentToken,
	CreatesCredential: true,
	Successor:         successorIs(http.MethodPost, "/me/agent-tokens"),
	WriteClass:        scopeSession,
	OAuthScopes:       routeScopeSet{model.ScopePerson, model.ScopeApprove},
	Shape: routeShape{
		Status: http.StatusCreated, Response: createAgentTokenResponse{}, Request: createAgentTokenInput{},
	},
})
