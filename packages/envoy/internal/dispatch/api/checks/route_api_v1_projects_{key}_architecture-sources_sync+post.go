package checks

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var RoutePostV1ProjectsKeyArchitectureSourcesSync = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/projects/{key}/architecture-sources/sync",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Import every architecture source of a project now, each whatever another's import did; 200 carries every updated row in the order the sources were added, each with its own last_error (an access failure included).",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).syncArchitectureSources(arg0, arg1)
	},
	// A second run finds what the first imported unchanged, and imports the rest.
	Resumes:    true,
	Successor:  core.SuccessorIs(http.MethodPost, "/projects/{key}/architecture-syncs"),
	WriteClass: routing.ScopeProject,
	Shape:      core.RouteShape{Status: http.StatusOK, Response: []model.ArchitectureSource{}},
})
