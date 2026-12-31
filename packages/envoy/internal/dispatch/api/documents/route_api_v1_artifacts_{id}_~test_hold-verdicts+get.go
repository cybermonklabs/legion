//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/_test/hold-verdicts",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Test hook: read what the store hold of this process decided for each SyncStatus it was offered for a socket of the document: the socket, the offer's order and the verdict, held, released or dropped by close.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).getHoldVerdicts(arg0, arg1)
	},
	TestHook: true,
	ID:       &core.IdRoute{Reason: "a test hook's document id, naming a live room rather than a stored document"},
	Read:     core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:    core.RouteShape{Status: http.StatusOK, Response: holdVerdicts{}},
})
