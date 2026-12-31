//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/_test/room-faults",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightDeploymentForAPI,
	Description: "Test hook: read the faults of this process's room bus that PUT /api/v1/artifacts/_test/room-faults set, and held, how many messages a hold keeps from being sent.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).getRoomFaults(arg0, arg1)
	},
	TestHook: true,
	Read:     core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:    core.RouteShape{Status: http.StatusOK, Response: roombus.FaultState{}},
})
