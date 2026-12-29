//go:build testhooks

package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/_test/ask-repair",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Test hook: run the ask repair for one issue and answer the ids of the asks it opened again.",
	Handler:     (*server).repairIssueAsksHook,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: askRepairHookAnswer{}},
})
