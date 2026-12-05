package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:            http.MethodPost,
	Pattern:           "/api/v1/me/agent-tokens",
	Auth:              authAny,
	Description:       "Mint a personal agent token {name, scopes?, projects?}. It lists no projects by default. A list with more than 16 distinct project keys or a key the caller cannot see is 400 TOKEN_PROJECTS_INPUT. Scopes default to the caller's scopes without p0. A set holding read mints a read-only token. Unknown scopes, approve without person, and read with approve or p0 are 400 TOKEN_SCOPES_INPUT. A scope other than read that the caller lacks is 403 OAUTH_SCOPE_REQUIRED. Only this response shows the plaintext token.",
	Handler:           (*server).createAgentToken,
	CreatesCredential: true,
	Successor:         successorIs(http.MethodPost, "/me/agent-tokens"),
	WriteClass:        scopeSession,
	OAuthScopes:       routeScopeSet{model.ScopePerson, model.ScopeApprove},
	Shape: routeShape{
		Status: http.StatusCreated, Response: createAgentTokenResponse{}, Request: createAgentTokenInput{},
	},
})
