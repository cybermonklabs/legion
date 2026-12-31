package checks

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/projects/{key}/architecture-source/sync",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Kept for dispatch clients older than this release, logged at warn: import every architecture source of a project now and answer one row, the first in id order whose last_error is set or else the first; 404 SOURCE_NOT_FOUND without a source. POST /api/v1/projects/{key}/architecture-sources/sync replaces it.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).syncSingularArchitectureSource(arg0, arg1)
	},
	// A second run finds what the first imported unchanged, and imports the rest.
	Resumes:     true,
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.DeletedFor(http.MethodPost, "/projects/{key}/architecture-syncs"),
	WriteClass:  core.ScopeProjectForAPI,
	Shape:       core.RouteShape{Status: http.StatusOK, Response: model.ArchitectureSource{}},
})
