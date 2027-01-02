package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Own: goingapi.OwnReview, Row: "Review", Lead: "Give your own verdict on a document (approve it, or ask for changes)", Words: map[string]string{"state": "verdict", "version": "version"}, Example: "request changes on the design doc: it misses the error cases",
			Since: goingapi.Since{Read: "GET /artifacts/{id}", Members: []string{"approval.review_version", "approval.review_documents"},
				Sends: map[string]string{"version": "approval.review_version", "documents": "approval.review_documents"}}},

		Method: http.MethodPost, Pattern: "/artifacts/{id}/reviews", Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Approve or request changes on a document, state: approved or changes_requested " +
			"(the person and approve scopes); changes_requested needs a reason (400 REASON_REQUIRED), and any other " +
			"state, or a version that is an integer below 1, is 400 INVALID_REVIEW (a version that is no integer 400 " +
			"INVALID_JSON). The review records the document's latest settled version, or, with an approval ask " +
			"open, the version that ask names for it, and then answers that ask, preserving its thread, and reviews every " +
			"document it named, each at the version it names. version is the version the caller read, a guard: a review " +
			"that would record another is 409 REVIEW_VERSION_MOVED, naming the version it would record, with nothing " +
			"written. documents is the approval.review_documents the caller read of GET /api/v2/artifacts/{id}, the " +
			"documents of an open request that names more than one, each at its version ([] for none), a guard too: a " +
			"review whose request names other documents, names or versions is 409 REVIEW_VERSION_MOVED with nothing written. Answers 201 " +
			"the review of this document. An approval is 409 SPEC_FORM when a text of a covered " +
			"document that it reviews breaks the form of The Spec (DISPATCH_SPEC_ROOTS), its body naming each text and " +
			"its rule, changes_reason the " +
			"text that a request for changes sends to the author; the form check does not refuse a request for " +
			"changes. 409 NO_VERSION, 409 ISSUE_CLOSED, 400 NOT_DOCUMENT, 400 " +
			"CAP_EXCEEDED for a reason past the bound, 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).createArtifactReviewV2,
		Resource: "reviews", Kind: routing.KindCollection, Key: "{id}",
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: artifactReviewV2Input{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: model.ArtifactReview{},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: core.SpecFormError{}}},
		},
		ApproveOnly: true,
		Scope:       routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact,
		IDs: documentkit.V2DocumentIDs(),
		Refusals: core.StoredVersionRefusals(core.SelectedPlanRefusals([]apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.DocumentMissingRefusal, core.IssueClosedRefusal, core.DocumentDeletedRefusal, core.ArtifactNotDocumentRefusal,
			core.ValuePastBoundRefusal, NoSettledVersionRefusal, reviewInvalidRefusal,
			core.ReasonMissingRefusal,
			{Condition: apicode.ReviewedVersionMoved, Code: apicode.ReviewVersionMoved},
			documentkit.SpecFormBrokenRefusal, core.DocumentServiceDownRefusal,
		}...)...),
	}
})
