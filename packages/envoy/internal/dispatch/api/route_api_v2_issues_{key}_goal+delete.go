package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/issues/{key}/goal", Auth: authAny, Versions: onlyV2,
		Resource: "goal", Kind: kindSingleton,
		Description: "Stop the issue's goal as a person. Send its current goal_id so a retry cannot stop a newer goal. The response identifies the stopped goal.",
		Handler:     s.deleteIssueGoal, Query: goalStopQuery{},
		Shape:       routeShape{Status: http.StatusOK, Response: goalAnswer{}},
		OAuthScopes: v2PersonScope, Scope: scopeProject, ProjectOf: projectPathIssue,
		CLI: []cliBinding{{Path: "goal stop", Bind: []cliBind{
			{cliInput: cliInput{partPath, "key"}, Flag: "--issue"},
			{cliInput: cliInput{partQuery, "goal_id"}, Flag: "--goal-id"},
		}, Examples: []string{"goal stop --issue DSP-1", "goal stop --issue DSP-2"}}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal,
			{Condition: apicode.GoalInputInvalid, Code: apicode.GoalInput},
			{Condition: apicode.GoalIDChanged, Code: apicode.GoalChanged},
		},
	}
})
