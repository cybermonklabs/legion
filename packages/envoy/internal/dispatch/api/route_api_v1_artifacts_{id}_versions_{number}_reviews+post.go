package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	OwnerRules:  []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/{id}/versions/{number}/reviews",
	Caller:      core.CallerRule{Kind: core.CallerPersonApproveForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Approve or request changes on one version of a document {state, reason?, actor?}: {number} is the version the caller read, and the route requires it. The review is recorded only when {number} is the version it would record, the document's latest settled version or, with an approval ask open, the version that ask names for the document; any other is 409 REVIEW_VERSION_MOVED, naming the version the review would record, with nothing written, and a {number} that is not a whole number of 1 or more is 400 INVALID_REVIEW. With an approval ask open the review answers it, preserving its thread, and reviews every document the ask named, each at the version the ask names. This is the route a client sends when the version is a guard: a build without it answers no route, rather than recording the review without the guard. An approval is 409 SPEC_FORM when a text of a covered document that it reviews breaks the form of The Spec. Its changes_reason is the text that a request for changes sends to the author. The form check does not refuse a request for changes.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).createArtifactVersionReview(arg0, arg1)
	},
	GoingExempt: goingWriteReview,
	Successor:   core.SuccessorIs(http.MethodPost, "/artifacts/{id}/reviews"),
	WriteClass:  core.ScopeProjectForAPI,
	ID:          &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	ApproveOnly: true,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: model.ArtifactReview{}, Request: createArtifactReviewInput{},
		Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: core.SpecFormError{}}},
	},
	DecisionBlockExempt: reviewExemption,
})
