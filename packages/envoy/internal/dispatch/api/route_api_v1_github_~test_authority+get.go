//go:build testhooks

package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/github/_test/authority",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightDeployment,
	Description: "Test hook: read durable GitHub authority without changing it. Visibility and proof answer validated_at_ms as epoch milliseconds. Generation answers a decimal string, or zero before any invalidation. Missing visibility or proof answers 404 NOT_FOUND.",
	Handler:     (*server).getGitHubAuthority,
	TestHook:    true,
	Read:        readNoHistory,
	Shape:       routeShape{Status: http.StatusOK, Response: githubAuthorityAnswer{}, Params: githubAuthorityQuery{}, NoETag: "The hook reads current durable state on every call."},
})
