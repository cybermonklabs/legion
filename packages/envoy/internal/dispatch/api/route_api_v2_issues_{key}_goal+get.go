package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/goal", Auth: authAny, Versions: onlyV2,
		Resource: "goal", Kind: kindSingleton, Read: readNoHistory,
		Description: "The issue's active goal, or null if it holds none. The goal identifies its holder and its objective, including the newest approved spec version when there is one.",
		Handler:     s.getIssueGoal,
		Shape:       routeShape{Status: http.StatusOK, Response: goalAnswer{}},
		NoCommand:   "The host reads this summary; dispatch goal read uses the issue items route so it can list the items with the goal.",
		Refusals:    listRefusals(issueMissingRefusal),
	}
})
