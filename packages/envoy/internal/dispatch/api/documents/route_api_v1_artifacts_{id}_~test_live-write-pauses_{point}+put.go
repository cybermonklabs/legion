//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Test hook: park the document's next live write at a point (before-lock, after-first-append, after-commit).",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).armLiveWritePause(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: routing.ScopeProject,
	ID:         &routing.IDRoute{Reason: "a test hook's document id, naming a live room rather than a stored document"},
	Shape:      core.RouteShape{Status: http.StatusNoContent},
})
