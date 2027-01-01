//go:build testhooks

package github

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/github/_test/authority",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightDeployment,
	Description: "Test hook: read durable GitHub authority without changing it. Visibility and proof answer validated_at_ms as epoch milliseconds. Generation answers a decimal string, or zero before any invalidation. Missing visibility or proof answers 404 NOT_FOUND.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getGitHubAuthority(arg0, arg1)
	},
	TestHook: true,
	Read:     core.ReadNoHistory,
	Shape:    core.RouteShape{Status: http.StatusOK, Response: githubAuthorityAnswer{}, Params: githubAuthorityQuery{}, NoETag: "The hook reads current durable state on every call."},
})
