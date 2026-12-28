package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerWalksIssueTree, store.OwnerJudgesCheckStanding, store.OwnerReadsCILaneEvidence, store.OwnerReadsCIReceiptGaps, store.OwnerReadsRepositoryReferences},
		Method:     http.MethodPost, Pattern: "/issues/{key}/results/dry-run", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Description: "The dry run of a result's record: the body POST /api/v2/issues/{key}/results takes, refused as " +
			"the record refuses it before it writes, and otherwise " +
			"answered 200 line, " +
			"the result line the record would answer, with nothing recorded and no event appended. " +
			resultLineMarksText + " A closed issue, " +
			"a screenshot and a check reworded while the record writes are refused by the record alone. " +
			"A pass of a check of any when whose negative_control is absent, empty or whitespace alone is 400 " +
			"NEGATIVE_CONTROL_REQUIRED, asked once the check is resolved, so after 400 UNKNOWN_CHECK; the record " +
			"asks it again after 409 ISSUE_CLOSED. 404 ISSUE_NOT_FOUND.",
		Handler:  s.dryRunIssueResultV2,
		Resource: "dry-run", Kind: kindComputation,
		Body:  requestBody{Kind: bodyJSON, Type: checkResultInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: checkResultDryRun{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Refusals: checkResultRefusals(),
	}
})
