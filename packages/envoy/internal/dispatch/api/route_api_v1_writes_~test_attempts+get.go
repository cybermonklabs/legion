//go:build testhooks

package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/writes/_test/attempts",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightDeployment,
	Description: "Test hook: the ended runs of a write's handler on this process, oldest first, for one method and one exact request path: each run's answer, what Postgres refused it, what it made durable and which document rooms it failed.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: s}).readWriteAttempts(arg0, arg1)
	},
	TestHook: true,
	Read:     core.ReadNoHistory,
	Shape: core.RouteShape{
		Status: http.StatusOK,
		Params: struct {
			Method string `query:"method" required:"true"`
			Path   string `query:"path" required:"true"`
		}{},
		Response: writeAttemptsAnswer{},
	},
})
