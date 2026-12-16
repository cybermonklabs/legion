package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/artifacts/_test/safe-delete",
	Auth:    authAny,
	Description: "Test hook: {capability_check_off, delete_count_fence_off, earlier_page_lists_off, event_omission_off, store_delay_ms} " +
		"sets every switch of the safe delete on this process at once, so a switch the body leaves out turns its check back on. " +
		"Answers 204; a negative store_delay_ms is 400 INVALID_BODY.",
	Handler:    (*server).setSafeDeleteSwitches,
	TestHook:   true,
	WriteClass: scopeDeployment,
	Shape:      routeShape{Status: http.StatusNoContent, Request: safeDeleteSwitchesInput{}},
})
