package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-bot/target-reports", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightOpenOnly, Resource: "target-reports", Kind: kindReport, Read: readNoHistory,
		Description: "Reads the complete target report batches of accepted build-service runs at a staging commit. Each batch identifies its staging push and includes the test results, selection and member heads. A commit with no complete accepted batch returns an empty list.",
		Handler:     s.getMergeBotTargetReports,
		Query:       mergeBotTargetReportsQuery{},
		Shape:       routeShape{Status: http.StatusOK, Response: mergeBotTargetReportsV2{}, Also: []routeAnswer{{Status: http.StatusNotFound}}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, repositoryPathInvalidRefusal,
			{Condition: apicode.MergeBotCommitInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
		},
	}
})
