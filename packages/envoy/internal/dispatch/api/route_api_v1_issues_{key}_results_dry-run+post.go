package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/results/dry-run",
	Auth:    authAny,
	Sight:   sightPath,
	Description: "Preview the line for a fresh result or a carry, using the same input and pre-write refusals as POST /api/v1/issues/{key}/results and returning {line} without recording a result or event. " + resultLineMarksText + " A closed issue, a screenshot and a check reworded while the record writes are refused by the record alone." +
		"\n\n" +
		resultCarryDescription + "\n\n" +
		"dispatch result --dry-run sends the record body to this route. It uses the record's pre-write " +
		"refusals. On success it gives 200 {line} using the session's current role. It writes no result row " +
		"or event.\n\n" +
		"Dry run has its own path. A server that does not serve it returns 404. Do not send an unknown flag " +
		"to the record route, which could ignore the flag and record the result.",
	Handler:        (*server).dryRunCheckResult,
	Successor:      successorIs(http.MethodPost, "/issues/{key}/results/dry-run"),
	WriteClass:     scopeProject,
	DelegationRead: true,
	Shape: routeShape{
		Status: http.StatusOK, Response: checkResultDryRun{}, Request: checkResultInput{},
	},
})
