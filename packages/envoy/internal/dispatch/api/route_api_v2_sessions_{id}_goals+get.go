package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/sessions/{id}/goals", Auth: authAny, Versions: onlyV2,
		Resource: "goals", Kind: kindReport, Read: readNoHistory,
		Description: "The goals the named session holds and the goals that contain an item it holds, within issues visible to the caller.",
		Handler:     s.getSessionGoals,
		Shape:       routeShape{Status: http.StatusOK, Response: sessionGoalsAnswer{}},
		IDs:         &idRoute{Reason: "the path names a session ID, not a UUID"},
		NoCommand:   "The host reads this report to restore a session's goal context.",
		Refusals:    listRefusals(apicode.Refusal{Condition: apicode.GoalInputInvalid, Code: apicode.GoalInput}),
	}
})
