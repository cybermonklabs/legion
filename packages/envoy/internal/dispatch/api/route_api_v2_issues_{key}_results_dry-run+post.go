package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/results/dry-run", Auth: authAny, Versions: onlyV2,
		Description: "The dry run of a result's record: the body POST /api/v2/issues/{key}/results takes, refused as " +
			"the record refuses it before it writes, and otherwise " +
			"answered 200 line, " +
			"the pull-request body line the record would answer, with nothing recorded and no event appended. A closed " +
			"issue and a screenshot are refused by the record alone, which judges them under its locks. A check " +
			"reworded while the record writes refuses nothing: the record reads the check again under those locks and " +
			"judges the result by the words it finds. 404 ISSUE_NOT_FOUND.",
		Handler:  s.dryRunIssueResultV2,
		Resource: "dry-run", Kind: kindComputation,
		Body:  requestBody{Kind: bodyJSON, Type: checkResultInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: checkResultDryRun{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Refusals: checkResultRefusals(),
	}
})
