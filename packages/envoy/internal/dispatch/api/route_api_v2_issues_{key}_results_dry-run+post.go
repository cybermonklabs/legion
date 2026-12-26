package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsCILaneEvidence, store.OwnerReadsCIReceiptGaps, store.OwnerWalksIssueTree},
		Method:     http.MethodPost, Pattern: "/issues/{key}/results/dry-run", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "The dry run of a result's record: the body POST /api/v2/issues/{key}/results takes, refused as " +
			"the record refuses it before it writes, and otherwise " +
			"answered 200 line, " +
			"the result line the record would answer, with nothing recorded and no event appended. " +
			resultLineMarksText + " A closed issue, " +
			"a screenshot and a check reworded while the record writes are refused by the record alone. " +
			"Only a before_merge pass with an absent, empty or whitespace-only negative_control returns 400 NEGATIVE_CONTROL_REQUIRED. " +
			"The dry run checks this after resolving the check. The record checks it after the closed-issue refusal. " +
			"404 ISSUE_NOT_FOUND.",
		Handler:  s.dryRunIssueResultV2,
		Resource: "dry-run", Kind: kindComputation,
		Body:  requestBody{Kind: bodyJSON, Type: checkResultInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: checkResultDryRun{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Refusals: checkResultRefusals(),
	}
})
