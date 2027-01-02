// Package approvals declares three writes by which a version of a document comes to stand approved: the
// request that asks a person, the plan review of a plan, and the approval of a child's design by the
// architect of its parent. Packages documents and issues/plans of internal/dispatch/api hold the
// handlers (documents.ApprovalOperations and plans.ParentApprovalOperations).
package approvals

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("approvals", routing.Policy{
	Versions: routing.OnlyV2,
	Kind:     routing.KindCollection,
})

var Request = routing.Declare(Operations, routing.Operation[RequestInput, RequestAnswer]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/artifacts/{id}/approval-requests",
		DefaultStatus: http.StatusCreated,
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
	},
	Policy: documentWrite("approval-requests", apicode.StoredVersionRefusals(apicode.SelectedPlanRefusals(
		apicode.ValuePastBoundRefusal, apicode.ArtifactNotDocumentRefusal,
		apicode.Refusal{Condition: apicode.ApproverReadsNoProject, Code: apicode.AssigneeNotAllowed},
		apicode.Refusal{Condition: apicode.ApprovalWaitsOnPerson, Code: apicode.ApprovalWaitsOnHuman},
		apicode.Refusal{Condition: apicode.NotTheSpec, Code: apicode.NotSpecDocument},
		noVerification,
		apicode.Refusal{Condition: apicode.ApprovalOfPlan, Code: apicode.PlanApprovedByReview},
		apicode.Refusal{Condition: apicode.SummaryBlank, Code: apicode.SummaryInput},
		apicode.SpecFormBrokenRefusal, apicode.DocumentServiceDownRefusal,
	)...)...),
	Answers: routing.AnswerForm{
		Also:     []routing.StatusBody{{Status: http.StatusOK, Body: ApprovalRequestV2{}}},
		Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: displaymodel.SpecFormError{}}},
	},
})

var ReviewPlan = routing.Declare(Operations, routing.Operation[ReviewPlanInput, ReviewPlanAnswer]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/artifacts/{id}/plan-reviews",
		DefaultStatus: http.StatusCreated,
		Description: "Record a plan review's approval of a plan version, any authenticated caller, on " +
			"an issue's plan.md alone, and only while it is a document (409 NOT_PLAN_DOCUMENT otherwise; for a plan an " +
			"upload stored as a file or an image, the refusal names its kind, and a Markdown upload under its name makes " +
			"it a document): version is any settled version from 1 to the latest (400 INVALID_REVIEW otherwise). A plan " +
			"is never sent to a person for approval, so POST /api/v2/artifacts/{id}/approval-requests refuses it; a " +
			"later plan version makes this approval stale, as a spec's goes stale. Answers 201 " +
			"the review. 409 NO_VERSION, 409 ISSUE_CLOSED, 404 ARTIFACT_NOT_FOUND.",
	},
	Policy: documentWrite("plan-reviews",
		apicode.Refusal{Condition: apicode.NotThePlan, Code: apicode.NotPlanDocument},
		apicode.Refusal{Condition: apicode.ReviewInvalid, Code: apicode.InvalidReview},
	),
})

var ApproveChild = routing.Declare(Operations, routing.Operation[ApproveChildInput, ApproveChildAnswer]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/issues/{key}/parent-approvals",
		DefaultStatus: http.StatusCreated,
		Description: "Use this route to approve a child's spec or test plan as the architect of its parent issue. " +
			"Use it only when both issues belong to the same project. " +
			"You can approve requirements that only divide work already approved for the parent. " +
			"You can approve a test plan that keeps the child's last approved checks at least as strong. " +
			"The test plan can add new checks and edit approved ones: you decide whether an edited check is still as strong. " +
			"A check that you map to a parent check must match it, but it can add subject or program marks. " +
			"A person must approve work outside the parent's approved scope, removal of approved child work, or a weaker check. " +
			"A person must also approve additions, edits, or removals of term definitions in the child's spec or Verification.\n\n" +
			"Use the child issue's key in the path. " +
			"Use spec_version for the current spec version you reviewed. " +
			"Use verification_version for the current version of the child's test plan, called Verification in Dispatch. " +
			"Give either version or both.\n\n" +
			"Use divides to pair each requirement added or changed since the child's last approved spec with the approved parent requirement it helps deliver. " +
			"If the child has no approved spec, include every requirement. " +
			"Use carries to pair each check you reuse from the parent with the link to its approved source. " +
			"Use the child block ID as the key in each map and the link to the parent block as the value. " +
			"A new check needs no map entry. " +
			"If you give a map, also give the version of the document it describes.\n\n" +
			"When Dispatch accepts your approval, it answers 201 with the approved versions, or 200 if each one stood approved already. " +
			"If a requested document is missing, unreadable, or at a different version, Dispatch approves neither document. " +
			"It refuses the request, unless the other document needs a person's approval. " +
			"The refusal says for each document you named what stands in the way and your next step. " +
			"Of a document that could be approved, it says that Dispatch can read the version you gave, or that this version is approved already. " +
			"If Dispatch can approve neither document, the code is the spec's: " +
			"409 REVIEW_VERSION_MOVED for a different version, 409 NO_VERSION for a document with no stored version, " +
			"404 ARTIFACT_NOT_FOUND for a missing spec and 409 NO_VERIFICATION_DOCUMENT for a missing test plan. " +
			"If a person must approve one of the versions you give, Dispatch records no new approval for either document. " +
			"Dispatch reports the document, its version, and why it needs a person's approval. " +
			"If a person requests changes, Dispatch blocks parent approval until a person approves the document. " +
			"A parent approval leaves any open request for a person's approval unchanged. " +
			"Use dispatch request-approval on the child issue to ask the person to approve that version. " +
			"You can request a person's approval even after the parent approves.",
	},
	Policy: routing.Policy{
		Resource:  "parent-approvals",
		Sight:     routing.SightPath,
		Scope:     routing.ScopeProject,
		Caller:    routing.Caller{Kind: routing.CallerProvenSession},
		ProjectOf: routing.ProjectPathIssue,
		Refusals: apicode.DocumentRefusals(apicode.SelectedPlanRefusals(
			apicode.ValueInvalidRefusal, apicode.OwnerBusyRefusal, apicode.IssueMissingRefusal, apicode.IssueClosedRefusal,
			apicode.DocumentMissingRefusal, noVerification, noVersion, apicode.ArtifactNotDocumentRefusal, apicode.SpecFormBrokenRefusal,
			apicode.Refusal{Condition: apicode.ReviewedVersionMoved, Code: apicode.ReviewVersionMoved},
			apicode.Refusal{Condition: apicode.ParentApprovalNotOwningArchitect, Code: apicode.ParentApproverRequired},
			apicode.Refusal{Condition: apicode.ParentApprovalExceedsAuthority, Code: apicode.ParentApprovalNeedsPerson},
		)...),
	},
	Answers: routing.AnswerForm{
		Also:     []routing.StatusBody{{Status: http.StatusOK, Body: ParentApprovalResponse{}}},
		Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: displaymodel.SpecFormError{}}},
	},
})

var (
	noVersion      = apicode.Refusal{Condition: apicode.NoSettledVersion, Code: apicode.NoVersion}
	noVerification = apicode.Refusal{Condition: apicode.VerificationDocumentMissing, Code: apicode.NoVerificationDocument}
)

func documentWrite(resource string, refusals ...apicode.Refusal) routing.Policy {
	return routing.Policy{
		Resource:  resource,
		Key:       "{id}",
		Sight:     routing.SightPath,
		Scope:     routing.ScopeProject,
		Caller:    routing.Caller{Kind: routing.CallerSignedIn},
		ProjectOf: routing.ProjectPathArtifact,
		IDs:       routing.DocumentIDs(),
		Refusals: append(refusals,
			apicode.ValueInvalidRefusal, apicode.OwnerBusyRefusal, apicode.DocumentMissingRefusal, apicode.DocumentDeletedRefusal, apicode.IssueClosedRefusal, noVersion,
		),
	}
}

type RequestInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body *ApprovalRequestInput
}

type ReviewPlanInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body CreatePlanReviewInput
}

type ApproveChildInput struct {
	routing.Chain
	Key  string `path:"key"`
	Body ParentApprovalInput
}

type RequestAnswer struct {
	Status int
	Body   ApprovalRequestV2
}

type ReviewPlanAnswer struct{ Body model.ArtifactReview }

type ApproveChildAnswer struct {
	Status int
	Body   ParentApprovalResponse
}

type ApprovalRequestInput struct {
	Actor               *model.Actor `json:"actor"`
	Summary             *string      `json:"summary" description:"The summary, at most 1,000 UTF-16 code units. Put supporting facts in the issue or in a document it links to."`
	IncludeVerification bool         `json:"include_verification"`
}

type ApprovalRequestV2 struct {
	Ask            *displaymodel.AskWriteV2              `json:"ask"`
	ArtifactID     string                                `json:"artifact_id"`
	Version        int                                   `json:"version"`
	Approval       displaymodel.ArtifactApprovalWithTree `json:"approval"`
	Coverage       []string                              `json:"coverage"`
	CoverageUnread bool                                  `json:"coverage_unread,omitempty"`
	IndexOwed      *displaymodel.IndexOwed               `json:"index_owed,omitempty"`
	SpecForm       *displaymodel.SpecFormSummary         `json:"spec_form,omitempty"`
}

// CreatePlanReviewInput states no member as required: the handler refuses a review with no version as it
// refuses one with a version that the plan does not have.
type CreatePlanReviewInput struct {
	Actor   *model.Actor `json:"actor"`
	Version int          `json:"version" description:"The settled version of the plan that the review approved. Every review names one: without it, the answer is 400 INVALID_REVIEW."`
}

// ParentApprovalInput names the version of at least one document.
type ParentApprovalInput struct {
	SpecVersion         int               `json:"spec_version,omitempty" minimum:"1"`
	VerificationVersion int               `json:"verification_version,omitempty" minimum:"1"`
	Divides             map[string]string `json:"divides,omitempty"`
	Carries             map[string]string `json:"carries,omitempty"`
}

var _ routing.JSONBodyValidator = (*ParentApprovalInput)(nil)

// ValidateJSONBody refuses an approval of no document. Huma passes over the schema's anyOf, whose arms
// state no type, so the caller reads this sentence.
func (input *ParentApprovalInput) ValidateJSONBody([]byte) error {
	if input.SpecVersion == 0 && input.VerificationVersion == 0 {
		return apicode.Refuse(apicode.InvalidInput, "Give spec_version, verification_version, or both.")
	}
	return nil
}

// TransformSchema states that an approval names a version, and that links need the version they belong to.
func (ParentApprovalInput) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.AnyOf = []*huma.Schema{{Required: []string{"spec_version"}}, {Required: []string{"verification_version"}}}
	schema.DependentRequired = map[string][]string{"divides": {"spec_version"}, "carries": {"verification_version"}}
	return schema
}

type ParentApprovalResponse struct {
	Reviews []model.ArtifactReview `json:"reviews"`
}
