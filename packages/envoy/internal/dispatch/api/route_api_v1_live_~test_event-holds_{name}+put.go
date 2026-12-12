package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/live/_test/event-holds/{name}",
	Auth:        authAny,
	Description: "Test hook: arm the event hold {name} on this process, {type, issue}: the first event write here whose appended event has that type and names that issue parks in its transaction just after its event row is inserted, until the hold is released; not fanned out; 409 PAUSE_ARMED when the hold is armed already.",
	Handler:     (*server).putEventHold,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: testHookOK{}, Request: eventHoldInput{}},
})
