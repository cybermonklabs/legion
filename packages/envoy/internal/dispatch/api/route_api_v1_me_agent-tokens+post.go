package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/me/agent-tokens",
	Auth:    authAny,
	Description: "Mint a personal agent token {name, scopes?}, or {name, scopes?, projects?} to give the token a project list: " +
		"scopes is the set the new token holds, defaulting to every scope the caller's own credential holds but p0, which a token holds only where the body names it. " +
		"projects is the token's project list, and it lists no projects by default: a list with more than 16 distinct project keys or a key the caller cannot see is 400 TOKEN_PROJECTS_INPUT. " +
		"A name that is blank after trimming is 400 AGENT_TOKEN_INPUT. " +
		"A set holding read mints a read-only token, which Dispatch answers on the GET routes it classes as reads and on the caller-introspection routes, and refuses every other route, 403 READ_ONLY_TOKEN: read alone, or read beside person. " +
		"A scope this deployment does not know, approve without person, or read beside approve or p0, is 400 TOKEN_SCOPES_INPUT; " +
		"a scope the caller does not hold itself, p0 among them, is 403 OAUTH_SCOPE_REQUIRED, and read needs none. " +
		"The answer is the one time the token's plaintext is shown." +
		" By default, scopes contains all the caller's scopes except p0. A token gets p0 only if the caller " +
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
