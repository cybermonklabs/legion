//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/_test/events",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightPath,
	Description: "Test hook: {type, payload} appends an artifact.removed or artifact.restored event to the issue " +
		"as the caller, using {} when payload is absent, and answers the event 201. An unknown issue is " +
		"404 ISSUE_NOT_FOUND; a missing or unsupported type is 400 INVALID_BODY.",
	Handler:    (*server).appendTestEvent,
	TestHook:   true,
	WriteClass: scopeDeployment,
	Shape:      routeShape{Status: http.StatusCreated, Response: model.Event{}, Request: testEventInput{}},
})
