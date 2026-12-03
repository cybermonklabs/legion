package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/results/dry-run",
	Auth:        authAny,
	Description: "The dry run of a result's record: the record's body, refused as the record refuses it before it writes (400 RESULT_INPUT, 400 RESULT_CONTRADICTS, 400 NEGATIVE_CONTROL_REQUIRED, 400 UNKNOWN_CHECK, 409 CHECK_AMBIGUOUS, 409 CHECK_PROVED_BY_CI, 400 RESULT_COMMIT_UNKNOWN, 502 GITHUB_UNREADABLE), and otherwise answered {line}, the pull-request body line the record would answer, with nothing recorded and no event appended. A pass whose negative_control, how the check was made to fail on purpose, is empty or holds only spaces is 400 NEGATIVE_CONTROL_REQUIRED before the check is resolved, as the record refuses it; a fail that names none is answered. A closed issue, a screenshot and a check reworded while the record writes are refused by the record alone.",
	Handler:     (*server).dryRunCheckResult,
	Successor:   successorIs(http.MethodPost, "/issues/{key}/results/dry-run"),
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusOK, Response: checkResultDryRun{}, Request: checkResultInput{},
	},
})
