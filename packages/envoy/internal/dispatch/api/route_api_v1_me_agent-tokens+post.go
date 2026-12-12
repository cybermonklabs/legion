package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/me/agent-tokens",
	Auth:    authAny,
	Description: "Mint a personal agent token {name, scopes?, expires_at?}: scopes is the set the new token holds, defaulting to every scope the caller's own credential holds but p0 and issue-create; a token holds p0 only where the body names it, and no mint gives issue-create. A set holding read mints a read-only token, which Dispatch answers on the GET routes it classes as reads and on the caller-introspection routes, and refuses every other route, 403 READ_ONLY_TOKEN: read alone, or read beside person. A scope this deployment does not know, approve without person, or read beside approve or p0, is 400 TOKEN_SCOPES_INPUT; a scope the caller does not hold itself, p0 among them, is 403 OAUTH_SCOPE_REQUIRED, and read needs none. expires_at, an RFC 3339 time, is when the token stops working: after now and at most 366 days after it by the database's clock, and 400 AGENT_TOKEN_INPUT otherwise; with none the token expires 90 days after the mint. From its expires_at on, the token is refused 401 TOKEN_EXPIRED. The answer is the one time the token's plaintext is shown." +
		" By default, scopes contains all the caller's scopes except p0 and issue-create. A token gets p0 only if the caller " +
		"specifies it. p0 can be the only scope. read alone or with person makes a read-only token. The " +
		"server accepts it only on routes classed as reads and on caller-introspection routes. It stores the " +
		"token in agent_read_tokens. A build " +
		"without support for that table returns 401 for the token. In Settings, Agent tokens labels read as " +
		"\"Read only\". The form shows p0 as \"Set P0\" after GET /api/v1/whoami returns p0. A confirmed box " +
		"sign-in token gets 403 BROWSER_SIGN_IN_REQUIRED on this route.",
	Handler:           (*server).createAgentToken,
	CreatesCredential: true,
	Successor:         successorIs(http.MethodPost, "/me/agent-tokens"),
	WriteClass:        scopeSession,
	OAuthScopes:       routeScopeSet{model.ScopePerson, model.ScopeApprove},
	Shape: routeShape{
		Status: http.StatusCreated, Response: createAgentTokenResponse{}, Request: createAgentTokenInput{},
	},
})
