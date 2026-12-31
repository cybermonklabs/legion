package conversations

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/broadcasts",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightOpenOnlyForAPI,
	Description: "Recent broadcasts, newest first, with their recipient and reply counts. Both count only the recipients whose copy the caller may read, and a broadcast with none is left out.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).listBroadcasts(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/broadcasts"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: []broadcastSummary{}},
})
