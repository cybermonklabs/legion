package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/artifacts/{id}/versions",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath, FullMembersOnly: true,
	OwnerRules: []store.OwnerRule{store.OwnerWalksIssueTree},
	Description: "Name the current document version. A retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes no version; an issue's decisions document once it is retired is 409 DECISIONS_ARE_NODES instead: a decision is a `decision` block in the spec." +
		" The id must be a UUID. " + core.PlanDocumentWriteText("Naming a version of"),
	Handler:     func(s *core.Server, w http.ResponseWriter, r *http.Request) { Of(s).CreateNamedVersion(w, r) },
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPost, "/artifacts/{id}/versions"),
	WriteClass:  routing.ScopeProject,
	ID:          &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: model.Version{}, Request: CreateVersionInput{},
	},
})
