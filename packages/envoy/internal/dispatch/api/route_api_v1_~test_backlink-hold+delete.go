package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/_test/backlink-hold",
	Auth:        authAny,
	Description: "Test hook: count again the issues this process was started holding from its backlink count's fill and mark loop (DISPATCH_TEST_BACKLINK_HOLD_ISSUES); its fill and mark loop count them at their next pass. 204 whether or not any were held.",
	Handler:     (*server).releaseBacklinkHold,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusNoContent},
})
