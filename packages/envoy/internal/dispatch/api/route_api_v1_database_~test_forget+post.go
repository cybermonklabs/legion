//go:build testhooks

package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/database/_test/forget",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightDeployment,
	Description: "Test hook: every process forgets the answers it kept from the database, keyed by its ids and counts, and keeps its pools.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: s}).forgetDatabase(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: routing.ScopeDeployment,
	Shape:      core.RouteShape{Status: http.StatusOK, Response: core.TestHookOK{}},
})
