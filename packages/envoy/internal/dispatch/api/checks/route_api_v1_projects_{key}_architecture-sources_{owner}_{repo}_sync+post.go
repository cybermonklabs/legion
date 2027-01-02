package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath, OnRequestPool: true,
	OwnerRules:  []ownerrule.Rule{store.OwnerImportsArchitecture},
	Description: "Import one architecture source's model now; 200 carries its updated row (last_error set when the import failed), 409 SOURCE_ACCESS a credential or branch problem.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).syncArchitectureSource(arg0, arg1)
	},
	// The installation that the source resolved again commits before the import does.
	Resumes:     true,
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPost, "/projects/{key}/architecture-syncs"),
	WriteClass:  routing.ScopeProject,
	Shape:       core.RouteShape{Status: http.StatusOK, Response: model.ArchitectureSource{}},
})
