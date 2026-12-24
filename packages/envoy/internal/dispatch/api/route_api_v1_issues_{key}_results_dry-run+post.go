package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/results/dry-run", ProjectOf: projectPathIssue,
	Auth:  authAny,
	Sight: SightPath,
	Description: "The dry run of a result's record: the record's body, refused as the record refuses it before it writes (400 RESULT_INPUT, 400 RESULT_CONTRADICTS, 400 UNKNOWN_CHECK, 409 CHECK_AMBIGUOUS, 409 CHECK_PROVED_BY_CI, 400 RESULT_COMMIT_UNKNOWN, 502 GITHUB_UNREADABLE, 400 NEGATIVE_CONTROL_REQUIRED), and otherwise answered {line}, the result line the record would answer, with nothing recorded and no event appended. " + resultLineMarksText + " A closed issue, a screenshot and a check reworded while the record writes are refused by the record alone. " +
		"Only a before_merge pass with an absent, empty or whitespace-only negative_control returns 400 NEGATIVE_CONTROL_REQUIRED. " +
		"The dry run checks this after resolving the check. The record checks it after the closed-issue refusal." +
		"\n\n" +
		"dispatch result --dry-run sends the record body to this route. It uses the record's pre-write " +
		"refusals. On success it gives 200 {line} using the session's current role. It writes no result row " +
		"or event.\n\n" +
		"A versioned reference must name the check's current words. If it does but the block index " +
		"still holds different words after one retry, the dry run returns 409 BLOCK_INDEX_OWED.\n\n" +
		"Dry run has its own path. A server that does not serve it returns 404. Do not send an unknown flag " +
		"to the record route, which could ignore the flag and record the result.",
	Handler:        (*server).dryRunCheckResult,
	GoingExempt:    "a dry run writes nothing; dispatch_result's record row is the write",
	Successor:      successorIs(http.MethodPost, "/issues/{key}/results/dry-run"),
	WriteClass:     scopeProject,
	DelegationRead: true,
	Shape: routeShape{
		Status: http.StatusOK, Response: checkResultDryRun{}, Request: checkResultInput{},
	},
})
