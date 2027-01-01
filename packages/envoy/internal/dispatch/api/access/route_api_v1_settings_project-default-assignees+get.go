package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/settings/project-default-assignees",
	Caller:  routing.Caller{Kind: routing.CallerPerson},
	Sight:   routing.SightOpenOnly,
	Description: "List every project that the caller sees with the person it defaults to, by project key: every project names one, and that person is the last step of the chain that decides who a question reaches. Needs the person scope, as the default names a person: a credential the deployment configured, the shared token or a pod's, holds none." +
		" The response is [{project, assignee}], in project key order. Every project has a default assignee. " +
		"No projects returns [].",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listProjectDefaultAssignees(arg0, arg1)
	},
	Successor: core.DeletedFor(http.MethodGet, "/projects?include=default_assignee"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: []projectDefaultAssignee{}},
})
