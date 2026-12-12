package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/results/_test/import",
	Auth:        authAny,
	Description: "Test hook: import one historical check result under its preassigned UUID after document settlement, with verified source text, mapped references, source actor and creation time, and an optional historical retraction. Refuses a CI-proved check with 409 CHECK_PROVED_BY_CI. Appends result events without publishing deliveries and adds no document version. Both hook switches and authentication are required before decoding.",
	Handler:     (*server).importResultFixture,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusCreated, Response: fixtureResultReceipt{}, Request: fixtureResultInput{}},
})
