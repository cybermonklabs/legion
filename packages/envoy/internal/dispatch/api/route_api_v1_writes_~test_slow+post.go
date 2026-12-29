//go:build testhooks

package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/writes/_test/slow",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightDeployment,
	Description: "Test hook: {method, path, delay_ms, refuse_notice} delays every keyed run of that method and path by delay_ms after its key is claimed, on the handler's own context. " +
		"refuse_notice is accepted only for POST /api/v2/issues/<key>/notice-comments and makes its keyed run answer a stored 403 ACTOR_SESSION_MISMATCH. " +
		"delay_ms: 0 with refuse_notice absent or false disarms both behaviors.",
	Handler:    (*server).armSlowWrite,
	TestHook:   true,
	WriteClass: scopeDeployment,
	Shape:      routeShape{Status: http.StatusOK, Response: testHookOK{}, Request: slowWriteInput{}},
})
