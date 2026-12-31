//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/_test/yjs-state",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Test hook: read this process's live room of a document as an encoded Yjs state, and the state a fresh load of its stored history decodes to.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).getYjsState(arg0, arg1)
	},
	TestHook: true,
	ID:       &core.IdRoute{Reason: "a test hook's document id, naming a live room rather than a stored document"},
	Read:     core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:    core.RouteShape{Status: http.StatusOK, Response: docs.YjsState{}},
})
