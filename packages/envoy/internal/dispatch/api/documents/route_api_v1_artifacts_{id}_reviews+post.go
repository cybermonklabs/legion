package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/{id}/reviews",
	Caller:      routing.Caller{Kind: routing.CallerPersonApprove},
	Sight:       routing.SightPath,
	Description: "Approve or request changes on a document's latest settled version; answers the open approval ask when present, preserving its thread, and reviews every document that ask named. An approval is 409 SPEC_FORM when a text of a covered document that it reviews breaks the form of The Spec. Its changes_reason is the text that a request for changes sends to the author. The form check does not refuse a request for changes.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).createArtifactReview(arg0, arg1)
	},
	GoingExempt: goingWriteReview,
	Successor:   core.SuccessorIs(http.MethodPost, "/artifacts/{id}/reviews"),
	WriteClass:  routing.ScopeProject,
	ID:          &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	ApproveOnly: true,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: model.ArtifactReview{}, Request: createArtifactReviewInput{},
		Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: core.SpecFormError{}}},
	},
})
