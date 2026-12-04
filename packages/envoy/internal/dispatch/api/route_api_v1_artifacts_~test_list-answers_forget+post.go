package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/_test/list-answers/forget",
	Auth:        authAny,
	Description: "Test hook: drop every comment list and activity feed answer each process keeps, answering once every process has.",
	Handler:     (*server).forgetListAnswers,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: testHookOK{}},
})
