package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/approval-requests", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Open an approval ask for a document's latest version, " +
			"any authenticated caller: include_verification puts the issue's Verification document beside the spec, each " +
			"at its own current version (409 NO_VERIFICATION_DOCUMENT when it has none, 409 NOT_SPEC_DOCUMENT on any document " +
			"but the issue's spec). A document a person approved before carries that approval on the ask. An open request " +
			"over a document it names is renewed or handed back to its person rather than a second one opened, but one " +
			"that waits on the person is 409 APPROVAL_WAITS_ON_HUMAN when this request gives another summary or another " +
			"document; a document approved throughout at its current version needs none. Answers " +
			"201 when the request opened, reworded or handed back the " +
			"request, 200 when it stood as asked, a follow it added included (ask null when nothing is asked); coverage, " +
			"on a request for the issue's spec, is one line per requirement with no check, or `the spec marks no " +
			"requirements`, empty for any other document and where coverage_unread says its read failed, and refuses " +
			"nothing. A request is 409 SPEC_FORM when a text of a covered document breaks the form of The Spec " +
			"(DISPATCH_SPEC_ROOTS), its body naming each text and its rule. When the named document " +
			"is in that scope, spec_form answers what the check read: root, texts (the checked texts by kind), terms " +
			"(the terms in the root's list) and unread, one line for each approved version under the root that Dispatch " +
			"could not read for that list. A repeat under an Idempotency-Key leaves spec_form out for a caller who " +
			"may not read every project. Where the person whom the request would wait on can't read the project, the answer is 400 ASSIGNEE_NOT_ALLOWED and nothing is written. " +
			"409 PLAN_APPROVED_BY_REVIEW for a plan, 409 NO_VERSION, 409 ISSUE_CLOSED, " +
			"400 SUMMARY_INPUT for a blank summary, 400 NOT_DOCUMENT, 404 ARTIFACT_NOT_FOUND.",
		Going:    goingapi.Declared{Row: "Ask for approval of", Words: map[string]string{"include_verification": "with its verification"}, Example: "request approval of the design doc"},
		Handler:  (&Server{Server: s}).requestArtifactApprovalV2,
		Resource: "approval-requests", Kind: routing.KindCollection, Key: "{id}",
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: ApprovalRequestInput{}, Optional: true},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: ApprovalRequestV2{},
			Also:     []routing.StatusBody{{Status: http.StatusOK, Body: ApprovalRequestV2{}}},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: core.SpecFormError{}}},
		},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact,
		IDs: documentkit.V2DocumentIDs(),
		Refusals: core.StoredVersionRefusals(core.SelectedPlanRefusals([]apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.DocumentMissingRefusal, core.IssueClosedRefusal, core.DocumentDeletedRefusal, core.ArtifactNotDocumentRefusal,
			core.ValuePastBoundRefusal, NoSettledVersionRefusal,
			{Condition: apicode.ApproverReadsNoProject, Code: apicode.AssigneeNotAllowed},
			{Condition: apicode.ApprovalWaitsOnPerson, Code: apicode.ApprovalWaitsOnHuman},
			{Condition: apicode.NotTheSpec, Code: apicode.NotSpecDocument},
			{Condition: apicode.VerificationDocumentMissing, Code: apicode.NoVerificationDocument},
			{Condition: apicode.ApprovalOfPlan, Code: apicode.PlanApprovedByReview},
			{Condition: apicode.SummaryBlank, Code: apicode.SummaryInput},
			documentkit.SpecFormBrokenRefusal, core.DocumentServiceDownRefusal,
		}...)...),
	}
})
