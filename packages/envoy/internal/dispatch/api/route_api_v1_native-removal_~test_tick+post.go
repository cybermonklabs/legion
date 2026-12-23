package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/native-removal/_test/tick",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: run one pass of this process's native removal latch's minute tick now, on the process the call reaches.",
	Handler:     (*server).tickNativeRemovalLatch,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: testHookOK{}},
})
