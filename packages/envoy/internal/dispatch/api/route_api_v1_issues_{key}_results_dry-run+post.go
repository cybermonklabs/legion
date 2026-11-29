package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/results/dry-run",
	Auth:        authAny,
	Description: "The dry run of a result's record: the record's body, refused as the record refuses it before it writes (400 RESULT_INPUT, 400 RESULT_CONTRADICTS, 400 UNKNOWN_CHECK, 409 CHECK_AMBIGUOUS, 409 CHECK_PROVED_BY_CI, 400 RESULT_COMMIT_UNKNOWN), and otherwise answered {line}, the pull-request body line the record would answer, with nothing recorded and no event appended. A closed issue and a screenshot are refused by the record alone, which judges them under its locks. A check reworded while the record writes refuses nothing: the record reads the check again under those locks and judges the result by the words it finds.",
	Handler:     (*server).dryRunCheckResult,
	Successor:   successorIs(http.MethodPost, "/issues/{key}/results/dry-run"),
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusOK, Response: checkResultDryRun{}, Request: checkResultInput{},
	},
})
