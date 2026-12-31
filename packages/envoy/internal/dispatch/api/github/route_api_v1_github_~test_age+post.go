//go:build testhooks

package github

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/github/_test/age",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightDeploymentForAPI,
	Description: "Test hook: change only the durable timestamp of GitHub visibility, proof, denial, token, pending_link or read_claim state. Times are relative to PostgreSQL now(). No matching record answers 404 NOTHING_TO_AGE.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).ageGitHubState(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: core.ScopeDeploymentForAPI,
	Shape:      core.RouteShape{Status: http.StatusNoContent, Request: githubAgeInput{}},
})
