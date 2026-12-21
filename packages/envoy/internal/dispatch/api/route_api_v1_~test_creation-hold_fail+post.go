package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/_test/creation-hold/fail",
	Auth:    authAny,
	Description: "Test hook: make this process's next read of the creation hold fail, once, whichever writer makes it. " +
		"A read of the hold is three reads, in this order: the live server processes, the Legion daemons' recorded " +
		"declarations, then the daemons legion_settings names; the body's read picks which one fails: fleet, " +
		"declarations or legion_settings. The write that read judges is refused 409 CREATION_HELD with the hold " +
		`unread ({"state":"unread"}). 404 TEST_HOOKS_OFF where the document service carries no test hooks.`,
	Handler:    (*server).failCreationHoldRead,
	TestHook:   true,
	WriteClass: scopeDeployment,
	Shape:      routeShape{Status: http.StatusNoContent, Request: creationHoldFailInput{}},
})
