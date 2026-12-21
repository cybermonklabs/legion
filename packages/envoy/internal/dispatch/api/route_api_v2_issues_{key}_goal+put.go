package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/goal", Auth: authAny, Versions: onlyV2,
		Resource: "goal", Kind: kindSingleton,
		Description: "Start a goal, or move it to another session. Only a person can start or move a goal. For an issue Legion runs, omit the body or name the current architect's session. For another issue, send the session_id that will hold it.",
		Handler:     s.putIssueGoal,
		Body:        requestBody{Kind: bodyJSON, Type: goalStartInput{}, Optional: true},
		Shape:       routeShape{Status: http.StatusOK, Response: goalAnswer{}},
		OAuthScopes: v2PersonScope, Scope: scopeProject, ProjectOf: projectPathIssue,
		CLI: []cliBinding{{Path: "goal start", Bind: []cliBind{
			{cliInput: cliInput{partPath, "key"}, Flag: "--issue"},
			{cliInput: cliInput{partBody, "session_id"}, Flag: "--session"},
		}, Examples: []string{"goal start --issue DSP-1 --session session-1", "goal start --issue DSP-1"}}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal, issueClosedRefusal,
			{Condition: apicode.GoalInputInvalid, Code: apicode.GoalInput},
			{Condition: apicode.GoalHolderBusy, Code: apicode.GoalSessionBusy},
			{Condition: apicode.GoalArchitectMissing, Code: apicode.GoalNoArchitect},
			{Condition: apicode.GoalHolderWrong, Code: apicode.GoalHolderForbidden},
		},
	}
})
