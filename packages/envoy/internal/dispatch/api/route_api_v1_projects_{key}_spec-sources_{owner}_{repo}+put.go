package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/projects/{key}/spec-sources/{owner}/{repo}",
	Caller:      callerRule{Kind: callerSignedIn},
	OwnerRules:  []store.OwnerRule{store.OwnerSessionProject},
	Description: "Name a repository a spec source of a project {branch}, the repository whose approved spec of The Spec the project holds, or change the branch of the one it is, after proving the GitHub App can read it and that branch is the name of a branch it has; a missing branch, a commit SHA, a relative ref (main~1, HEAD) or a refs/ path is 409 SOURCE_ACCESS naming the value and the repository, as a credential problem is, and nothing is written. A source stays on until it is removed. Moving a source to another branch can take the repository's issues out of the person gate, so it needs the person scope (403 OAUTH_SCOPE_REQUIRED otherwise); naming a new source, or saving one on the branch it has, needs none. Appends settings.spec_source.updated and answers 200 the source. A blank branch is 400 SOURCE_INPUT, and a project that does not exist is 404.",
	Handler:     (*server).putSpecSource,
	// No Successor: a merge on main adds this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.
	WriteClass: scopeProject,
	Shape: routeShape{
		Status: http.StatusOK, Response: model.SpecSource{}, Request: putSpecSourceInput{},
	},
})
