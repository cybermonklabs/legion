package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/approval-requests", Auth: authAny, Versions: onlyV2,
		Description: approvalRequestText(apiV2) +
			" The v2 answer has artifact_id, version, approval, coverage, coverage_unread and ask. It answers 200 " +
			"with ask null when all named documents already stand approved at their current versions. Otherwise ask has the v2 ask-write " +
			"shape. spec_form is present only when the named document is in scope and this call judges it. " +
			"400 NOT_DOCUMENT for a file or image, 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.requestArtifactApprovalV2,
		Resource: "approval-requests", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyJSON, Type: approvalRequestInput{}, Optional: true},
		Shape: routeShape{
			Status: http.StatusCreated, Response: approvalRequestV2{},
			Also:     []routeAnswer{{Status: http.StatusOK, Body: approvalRequestV2{}}},
			Refusals: []routeAnswer{{Status: http.StatusConflict, Body: specFormError{}}},
		},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		IDs: v2DocumentIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, documentMissingRefusal, issueClosedRefusal, documentDeletedRefusal, artifactNotDocumentRefusal,
			valuePastBoundRefusal, noSettledVersionRefusal,
			{Condition: apicode.ApprovalWaitsOnPerson, Code: apicode.ApprovalWaitsOnHuman},
			{Condition: apicode.NotTheSpec, Code: apicode.NotSpecDocument},
			{Condition: apicode.VerificationDocumentMissing, Code: apicode.NoVerificationDocument},
			{Condition: apicode.ApprovalOfPlan, Code: apicode.PlanApprovedByReview},
			{Condition: apicode.SummaryBlank, Code: apicode.SummaryInput},
			specFormBrokenRefusal,
		},
	}
})
