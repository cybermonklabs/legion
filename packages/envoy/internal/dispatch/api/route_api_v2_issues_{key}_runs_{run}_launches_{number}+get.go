package api

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/runs/{run}/launches/{number}", Caller: callerRule{Kind: callerReportSession}, Versions: onlyV2,
		Sight: sightPath, Read: readNoHistory,
		Description: "Check whether the task's current confirmed launch may receive its work. The caller's credential must prove the exact bound worker session.",
		Handler:     s.getTaskLaunch, Resource: "launches", Kind: kindItem, Key: "{run}/{number}",
		Query: report.TaskLaunchQuery{}, Shape: routeShape{Status: http.StatusOK, Response: report.TaskLaunchEligibility{}},
		NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal,
			runReportMissingRefusal, runReportConflictRefusal},
	}
})
