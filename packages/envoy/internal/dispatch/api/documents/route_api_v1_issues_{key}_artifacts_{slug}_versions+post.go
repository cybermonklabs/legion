package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/artifacts/{slug}/versions",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath, FullMembersOnly: true,
	OwnerRules: []store.OwnerRule{store.OwnerWalksIssueTree},
	Description: "Name the current version of an issue document, by slug or unambiguous filename. A retired document, which only its slug finds, is 409 DOCUMENT_RETIRED, and the issue's decisions document once it is retired 409 DECISIONS_ARE_NODES, as POST /api/v1/artifacts/{id}/versions answers them. " +
		core.PlanDocumentWriteText("Naming a version of"),
	Handler:     func(s *core.Server, w http.ResponseWriter, r *http.Request) { Of(s).CreateNamedVersion(w, r) },
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.DeletedFor(http.MethodPost, "/artifacts/{id}/versions"),
	WriteClass:  routing.ScopeProject,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: model.Version{}, Request: CreateVersionInput{},
	},
})
