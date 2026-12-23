package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/_test/events",
	Auth:    authAny,
	Sight:   sightPath,
	Description: "Test hook: {type, payload} appends to the issue an event of any type, one no writer of this build appends " +
		"among them, with the payload ({} where the body gives none), as the caller, and answers the event 201. An issue " +
		"that does not exist is 404 ISSUE_NOT_FOUND; a body with no type 400 INVALID_BODY.",
	Handler:    (*server).appendTestEvent,
	TestHook:   true,
	WriteClass: scopeDeployment,
	Shape:      routeShape{Status: http.StatusCreated, Response: model.Event{}, Request: testEventInput{}},
})
