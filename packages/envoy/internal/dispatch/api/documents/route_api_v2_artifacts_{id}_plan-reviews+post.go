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
		Method: http.MethodPost, Pattern: "/artifacts/{id}/plan-reviews", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Record a plan review's approval of a plan version, any authenticated caller, on " +
			"an issue's plan.md alone, and only while it is a document (409 NOT_PLAN_DOCUMENT otherwise; for a plan an " +
			"upload stored as a file or an image, the refusal names its kind, and a Markdown upload under its name makes " +
			"it a document): version is any settled version from 1 to the latest (400 INVALID_REVIEW otherwise). A plan " +
			"is never sent to a person for approval, so POST /api/v2/artifacts/{id}/approval-requests refuses it; a " +
			"later plan version makes this approval stale, as a spec's goes stale. Answers 201 " +
			"the review. 409 NO_VERSION, 409 ISSUE_CLOSED, 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).createArtifactPlanReviewV2,
		Resource: "plan-reviews", Kind: routing.KindCollection, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: CreatePlanReviewInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: model.ArtifactReview{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact,
		IDs: documentkit.V2DocumentIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.DocumentMissingRefusal, core.IssueClosedRefusal, core.DocumentDeletedRefusal, NoSettledVersionRefusal, reviewInvalidRefusal,
			{Condition: apicode.NotThePlan, Code: apicode.NotPlanDocument},
		},
		RefusalForm: routing.RefusalProblem,
		Going:       goingapi.Declared{Own: goingapi.OwnApproval, Row: "Approve the plan of", Words: map[string]string{"version": "version"}, Example: "sign off on the plan"},
	}
})
