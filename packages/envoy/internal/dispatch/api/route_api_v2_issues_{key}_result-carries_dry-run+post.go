package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerJudgesChecks, store.OwnerWalksIssueTree},
		Method:     http.MethodPost, Pattern: "/issues/{key}/result-carries/dry-run", Caller: callerRule{Kind: callerSignedIn},
		Sight:       sightPath,
		Description: "Preview the line POST /issues/{key}/result-carries would answer. It takes the same body and checks the carry without storing a result or appending an event. A closed issue, a screenshot and a check reworded while writing are judged only by the record. " + resultCarryDescription,
		Handler:     s.dryRunResultCarry,
		GoingExempt: "a dry run writes nothing; dispatch_result's record row is the write",
		Resource:    "dry-run", Kind: kindComputation,
		Body:  requestBody{Kind: bodyJSON, Type: carryCheckResultInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: checkResultDryRun{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Refusals: carryResultRefusals(),
	}
})
