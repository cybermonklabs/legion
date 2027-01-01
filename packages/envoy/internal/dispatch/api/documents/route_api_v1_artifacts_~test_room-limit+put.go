//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/artifacts/_test/room-limit",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightDeploymentForAPI,
	Description: "Test hook: {full} true takes the whole limit on the open documents of the process the call reached, as documents in use would, and closes those that nothing uses; false gives it back. " +
		"While it is held, a page that opens a document that is not open is refused with 4503 DOC_BUSY.",
	Handler: func(s *core.Server, w http.ResponseWriter, r *http.Request) {
		(&Server{Server: s}).holdRoomLimit(w, r)
	},
	TestHook:   true,
	WriteClass: core.ScopeDeploymentForAPI,
	Shape:      core.RouteShape{Status: http.StatusNoContent, Request: roomLimitInput{}},
})
