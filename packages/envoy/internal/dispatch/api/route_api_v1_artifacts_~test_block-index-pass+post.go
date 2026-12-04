package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/_test/block-index-pass",
	Auth:        authAny,
	Description: "Test hook: run one block-index reconciliation pass on every process now, answering once each has run one.",
	Handler:     (*server).runBlockIndexPass,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: testHookOK{}},
})
