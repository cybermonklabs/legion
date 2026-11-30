package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/projects/{key}/spec-sources/{owner}/{repo}",
	Auth:        authAny,
	Description: "Name a repository a spec source of a project {branch}, or change the branch of the one it is, and turn it on: from then on an issue of that repository holds a change request, and the approval of its spec writes the request into the repository's approved spec or is refused. A blank branch is 400 SOURCE_INPUT.",
	Handler:     (*server).putSpecSource,
	// No Successor: a merge on main adds this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusOK, Response: model.SpecSource{}, Request: putSpecSourceInput{},
	},
})
