package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/artifacts/_test/safe-delete",
	Auth:    authAny,
	Description: "Test hook: {capability_check_off, delete_count_fence_off, generation_check_off, fail_next_append, store_delay_ms, " +
		"observer_delay_ms, hold_off_artifact} sets every switch of the safe delete on this process at once, so a switch the body " +
		"leaves out turns its check back on. Answers 204; a negative store_delay_ms or observer_delay_ms, or a fail_next_append or " +
		"hold_off_artifact that is neither empty nor a document's id, is 400 INVALID_BODY.",
	Handler:    (*server).setSafeDeleteSwitches,
	TestHook:   true,
	WriteClass: scopeDeployment,
	Shape:      routeShape{Status: http.StatusNoContent, Request: safeDeleteSwitchesInput{}},
})
