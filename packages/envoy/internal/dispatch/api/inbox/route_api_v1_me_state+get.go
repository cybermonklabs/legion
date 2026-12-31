package inbox

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/me/state",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightUntilPrivateForAPI,
	Description: "The caller's per-issue read state.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getUserState(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/me/marks?kind=issue"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: userState{}},
})
