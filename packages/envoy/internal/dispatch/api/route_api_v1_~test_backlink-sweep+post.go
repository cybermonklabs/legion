package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/_test/backlink-sweep",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: one whole sweep of this process's backlink count definition under the daily sweep's lease and outside its daily period, tried again while another sweep holds the lease; 204 once the sweep has ended, 500 TEST_HOOK_FAILED for a sweep that stopped or a process that holds no definition.",
	Handler:     (*server).sweepBacklinkCounts,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusNoContent},
})
