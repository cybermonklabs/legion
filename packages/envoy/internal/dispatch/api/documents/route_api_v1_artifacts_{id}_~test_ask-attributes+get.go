//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/_test/ask-attributes",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Test hook: read the attributes each ask block of a document holds in this process's live tree, the tree a browser edits, which no rendering filters: {blocks: {block id: {attribute: value, ...}}}, every attribute but the block's id.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).getLiveAskAttributes(arg0, arg1)
	},
	TestHook: true,
	ID:       &core.IdRoute{Reason: "a test hook's document id, naming a live room rather than a stored document"},
	Read:     core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:    core.RouteShape{Status: http.StatusOK, Response: liveAskAttributes{}},
})
