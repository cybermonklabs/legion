package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/live/_test/event-holds",
	Auth:        authAny,
	Description: "Test hook: release every event hold on this process, letting each write parked at one commit.",
	Handler:     (*server).releaseEventHolds,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: testHookOK{}},
})
