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
	Pattern: "/api/v1/projects/{key}/artifacts/{slug}/versions",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath, FullMembersOnly: true,
	OwnerRules:  []store.OwnerRule{store.OwnerWalksIssueTree},
	Description: "Name the current version of a project document, by slug or unambiguous filename. A retired document, which only its slug finds, is 409 DOCUMENT_RETIRED, as POST /api/v1/artifacts/{id}/versions answers it.",
	Handler:     func(s *core.Server, w http.ResponseWriter, r *http.Request) { Of(s).CreateNamedVersion(w, r) },
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.DeletedFor(http.MethodPost, "/artifacts/{id}/versions"),
	WriteClass:  routing.ScopeProject,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: model.Version{}, Request: CreateVersionInput{},
	},
})
