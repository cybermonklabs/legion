package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/goals/{goal_id}/local-ends", Auth: authAny, Versions: onlyV2,
		Resource: "local-ends", Kind: kindCollection,
		Description: "Record that the goal holder's local host ended a goal early. Recording a local end does not stop the Dispatch goal. Repeating the same session, host goal ID and kind returns the original record.",
		Handler:     s.recordGoalLocalEnd, Body: requestBody{Kind: bodyJSON, Type: goalLocalEndInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: model.GoalLocalEnd{}},
		Scope: scopeProject, ProjectOf: projectPathGoal,
		IDs:       &idRoute{Reason: "a report must name the host's exact Dispatch goal UUID"},
		NoCommand: "The host records its local goal end through this route.",
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.GoalInputInvalid, Code: apicode.GoalInput},
			{Condition: apicode.GoalHolderWrong, Code: apicode.GoalHolderForbidden},
			{Condition: apicode.GoalMissing, Code: apicode.GoalNotFound},
		},
	}
})
