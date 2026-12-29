package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/_test/room-faults",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightDeployment,
	Description: "Test hook: read the faults of this process's room bus that PUT /api/v1/artifacts/_test/room-faults set, and held, how many messages a hold keeps from being sent.",
	Handler:     (*server).getRoomFaults,
	TestHook:    true,
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: roombus.FaultState{}},
})
