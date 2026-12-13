package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/settings/project-default-assignees",
	Auth:    authAny,
	Description: "List every project with the person it defaults to, by project key: every project names one, and that person is the last step of the chain that decides who a question reaches. Needs the people scope, as the default names a person: a credential the deployment configured, the shared token or a pod's, holds none." +
		" The response is [{project, assignee}], in project key order. Every project has a default assignee. " +
		"No projects returns [].",
	Handler:   (*server).listProjectDefaultAssignees,
	Successor: deletedFor(http.MethodGet, "/projects?include=default_assignee"),
	// An assignee picker reads which person each project defaults to, so the route needs the
	// people scope.
	OAuthScopes: routeScopeSet{model.ScopePeople},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []projectDefaultAssignee{}},
})
