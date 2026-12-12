package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/live/_test/event-holds/{name}",
	Auth:        authAny,
	Description: "Test hook: release the event hold {name} on this process, letting the write parked at it commit, and answer {armed, parked} as the hold stood.",
	Handler:     (*server).releaseEventHold,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: eventHoldState{}},
})
