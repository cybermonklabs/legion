package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/_test/create",
	Auth:        authAny,
	Description: "Test hook: create an issue with an empty pristine primary scaffold under the copy map's target UUID and the source primary's creator and creation time, before its first graph statement. Accepts no document text; returns the normal issue with its primary artifact id for the artifact importer.",
	Handler:     (*server).createFixtureIssue,
	TestHook:    true,
	WriteClass:  scopeProjectInBody,
	Shape:       routeShape{Status: http.StatusCreated, Response: model.Issue{}, Request: fixtureIssueInput{}, Advice: writeAdvice{}},
})
