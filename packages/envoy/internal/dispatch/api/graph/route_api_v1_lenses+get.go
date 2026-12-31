package graph

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/lenses",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightUntilPrivateForAPI,
	Description: "The lenses invoked on one node, and each chain of triggered lenses they stand in: ?on= the node's dispatch:// address (or its store address as /nodes/{id} takes one), " + lensNodeText + ", and an empty on is 400 INVALID_QUERY. " + core.BlockIndexOwedDescription("An unpinned address of a block", core.BlockIndexOwedResolved) + ". It takes no other query: nothing chooses a kind, an edge or a depth. " + lensAnswerText("/api/v1/references"),
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).listLenses(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/lenses"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: nodeLenses{}, Params: lensesQuery{}},
})
