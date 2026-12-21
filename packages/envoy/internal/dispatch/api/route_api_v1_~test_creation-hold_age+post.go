package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/_test/creation-hold/age",
	Auth:    authAny,
	Description: "Test hook: move the renewed_at of the recorded declaration of one project's Legion daemon back by " +
		"age_ms milliseconds, so a test judges a record no request renewed for two declaration periods without " +
		"waiting them out. No record of that project answers 404 NOTHING_TO_AGE.",
	Handler:    (*server).ageDaemonDeclaration,
	TestHook:   true,
	WriteClass: scopeDeployment,
	Shape:      routeShape{Status: http.StatusNoContent, Request: creationHoldAgeInput{}},
})
