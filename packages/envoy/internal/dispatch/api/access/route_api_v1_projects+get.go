package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightOpenOnly,
	Description: "List the projects the caller can read. A project with a default repository carries it as default_repo, and a project with none carries no default_repo. Each project carries proven_sessions, true while its proven-sessions setting is on (PUT and DELETE /api/v1/projects/{key}/proven-sessions). A project's default assignee is not listed here: GET /api/v1/settings/project-default-assignees reads it, with the person scope." +
		" Projects sort by key. Each row has key, name, open_asks, gated_steps, proven_sessions, and " +
		"created_at. default_repo is present only when the project has a default repository.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listProjects(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/projects"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: []model.Project{}},
})
