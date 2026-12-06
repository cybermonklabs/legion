package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/projects/{key}/_test/visibility",
	Auth:        authAny,
	Description: "Test hook: {visibility: public or private} changes the project's stored visibility and appends its project.access_changed event in one transaction. Every process reads the committed change. Answers the project's access after the change.",
	Handler:     (*server).setProjectVisibilityForTest,
	TestHook:    true,
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusOK, Response: model.ProjectAccess{}, Request: projectVisibilityTestInput{},
	},
})
