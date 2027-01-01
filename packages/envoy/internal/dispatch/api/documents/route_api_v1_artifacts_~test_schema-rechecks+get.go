//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/_test/schema-rechecks",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightDeployment,
	Description: "Test hook: count this process's schema-admission re-check passes and the document sockets they closed, and read the live window that paces them.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getSchemaRechecks(arg0, arg1)
	},
	TestHook: true,
	Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:    core.RouteShape{Status: http.StatusOK, Response: docs.SchemaRecheckCounts{}},
})
