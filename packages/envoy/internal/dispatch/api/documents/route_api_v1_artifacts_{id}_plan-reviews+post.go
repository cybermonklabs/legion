package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var RoutePostV1ArtifactsIdPlanReviews = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/artifacts/{id}/plan-reviews",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Record a plan review's approval of a plan version: {version}, on an issue's plan.md alone, and only while it is a document (409 NOT_PLAN_DOCUMENT otherwise; for a plan an upload stored as a file or an image, the refusal names its kind, and a Markdown upload under its name makes it a document). A plan is never sent to a person for approval, so POST /api/v1/artifacts/{id}/approval-requests refuses it with 409 PLAN_APPROVED_BY_REVIEW; a later plan version makes this approval stale, as a spec's goes stale." +
		" The route writes an approved review of kind plan_review and emits artifact.approved. The plan shows " +
		"as approved if this is its latest review and names its current version. A later version makes the " +
		"approval stale unless it carries the approval. The document must belong to an issue and have the " +
		"plan role. A document with no role and slug plan-md also qualifies when it belongs to an issue. A " +
		"plan with no settled version returns 409 NO_VERSION. A version outside the plan's settled version " +
		"range returns 400 INVALID_REVIEW. A carried review keeps the original kind. If an eligible later " +
		"version restores the approved text, its carried approval is still of kind plan_review, not a " +
		"person's review.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).createArtifactPlanReview(arg0, arg1)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/artifacts/{id}/plan-reviews"),
	WriteClass: routing.ScopeProject,
	ID:         &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: model.ArtifactReview{}, Request: CreatePlanReviewInput{},
	},
})
