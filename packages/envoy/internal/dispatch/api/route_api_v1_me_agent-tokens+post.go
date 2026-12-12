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
		"scopes is the set the new token holds, defaulting to the caller's own scopes except p0 and issue-create. A browser's default remains person and approve. " +
		"A token holds p0 or issue-create only where the body names it, and either can be held alone. " +
		"projects is the token's project list, and it lists no projects by default: a list with more than 16 distinct project keys or a key the caller cannot see is 400 TOKEN_PROJECTS_INPUT. " +
		"A name that is blank after trimming is 400 AGENT_TOKEN_INPUT. " +
		"A set holding read mints a read-only token: read alone or beside person. Dispatch serves it only on routes classed as reads and caller-introspection routes, refusing every other route with 403 READ_ONLY_TOKEN. " +
		"An unknown scope, approve without person, or read beside approve, p0 or issue-create is 400 TOKEN_SCOPES_INPUT. Except for read, a scope the caller does not hold is 403 OAUTH_SCOPE_REQUIRED, including when it names issue-create. " +
		"The answer is the one time the token's plaintext is shown." +
		" Read-only tokens are stored in agent_read_tokens, so a build without that table returns 401 for them. Settings labels read as \"Read only\", p0 as \"Set P0\", and issue-create as \"Create issues\". It offers p0 and issue-create only after GET /api/v1/whoami names the corresponding scope. A confirmed box sign-in token gets 403 BROWSER_SIGN_IN_REQUIRED on this route.",
	Handler:           (*server).createAgentToken,
	CreatesCredential: true,
	Successor:         successorIs(http.MethodPost, "/me/agent-tokens"),
	WriteClass:        scopeSession,
	OAuthScopes:       routeScopeSet{model.ScopePerson, model.ScopeApprove},
	Shape: routeShape{
		Status: http.StatusCreated, Response: createAgentTokenResponse{}, Request: createAgentTokenInput{},
	},
})
