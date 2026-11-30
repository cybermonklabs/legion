package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/projects/{key}/spec-sources/{owner}/{repo}",
	Auth:        authAny,
	Description: "Name a repository a spec source of a project {branch}, the repository whose approved spec of The Spec the project holds, or change the branch of the one it is, and turn it on. Answers 200 the source. A blank branch is 400 SOURCE_INPUT, and a project that does not exist is 404.",
	Handler:     (*server).putSpecSource,
	// No Successor: a merge on main adds this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.
	WriteClass: scopeProject,
	Shape: routeShape{
		Status: http.StatusOK, Response: model.SpecSource{}, Request: putSpecSourceInput{},
	},
})
