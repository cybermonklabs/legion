package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/runs/{run}/launches/{number}", Auth: authBearer, Versions: onlyV2,
		Sight: sightPath, Read: readNoHistory,
		Description: "Check an exact confirmed task launch. The executing project daemon sends X-Dispatch-Task-Session, " +
			"X-Dispatch-Task-Team and X-Dispatch-Task-Binding together to check whether the worker may receive work. " +
			"The bound worker proves its own session and omits those headers when receiving notices about its launch.",
		Handler: s.getTaskLaunch, Resource: "launches", Kind: kindItem, Key: "{run}/{number}",
		Query: taskLaunchQuery{}, Shape: routeShape{Status: http.StatusOK, Response: taskLaunchEligibility{}},
		NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal,
			runReportMissingRefusal, runReportConflictRefusal},
	}
})
