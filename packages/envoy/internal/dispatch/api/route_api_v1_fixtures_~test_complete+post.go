package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/fixtures/_test/complete",
	Auth:        authAny,
	Description: "Test hook: check the whole preassigned ids map against comments, asks, messages and check_results in one snapshot. Refuses repeated source or target identities, and returns 409 FIXTURE_INCOMPLETE naming every unconsumed kind, source and target. Returns {complete: true, checked, missing: []} only when every mapped target exists in its kind's table. Both hook switches and authentication are required before decoding.",
	Handler:     (*server).completeFixtureImport,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: fixtureCompleteReceipt{}, Request: fixtureCompleteInput{}},
})
