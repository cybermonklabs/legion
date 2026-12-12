package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/live/_test/list-settings",
	Auth:        authAny,
	Description: "Test hook: set the list views' settings on every process: {inbox_bound, open_gap_limit, roster_stored}, each optional; the values left out stay as they are.",
	Handler:     (*server).putListSettings,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: testHookOK{}, Request: listSettingsInput{}},
})
