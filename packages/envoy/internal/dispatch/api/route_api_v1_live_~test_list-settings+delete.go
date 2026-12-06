package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/live/_test/list-settings",
	Auth:        authAny,
	Description: "Test hook: clear the list mark delivery log and set every list view setting back to its default on every process: inbox_bound 500, open_gap_limit 1000, roster_stored the process's boot setting.",
	Handler:     (*server).resetListSettings,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: testHookOK{}},
})
