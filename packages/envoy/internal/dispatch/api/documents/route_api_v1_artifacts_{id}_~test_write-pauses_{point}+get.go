//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/_test/write-pauses/{point}",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Test hook: wait until a write of caller content parks at the armed pause.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).awaitWriteParked(arg0, arg1)
	},
	TestHook: true,
	ID:       &routing.IDRoute{Reason: "a test hook's document id, naming the document a write will reach rather than one the hook reads"},
	Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: writePauseState{}, Params: writePauseQuery{},
	},
})
