package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/delivery", Auth: authAny, Versions: onlyV2, ProjectOf: projectPathProject,
		Sight: SightPath,
		Read:  readNoHistory,
		Description: "A project's Delivery numbers over [from, to) (RFC3339; default the last 7 days, at most 84), each as the " +
			"telemetry store's views compute it, which Dispatch serves as it reads it and computes none of: lead_times, the " +
			"pull requests credited to the project's issues that merged in the window, opened to merged, a row for each merge " +
			"day and one for the whole window (period day or window: merged, p50, p90 and max minutes; events.project_lead_times), " +
			"and ci_runs, the workflow runs of the project's repositories started in the window, the whole window's row for each " +
			"repository, workflow and event (runs, success, failure, cancelled, success_rate, p50 and p90 minutes; " +
			"events.project_ci_runs). telemetry says whether the store was read: state configured with a null note; " +
			"not_configured with the note \"telemetry not configured\" on a deployment with no telemetry reader; failed with " +
			"the note \"telemetry read failed: \" and the read's error. Both lists are empty unless it is configured. " +
			"400 INVALID_QUERY for a from or to that is no RFC3339 time, a from not before to or a window wider than 84 days; " +
			"404 PROJECT_NOT_FOUND for a project that does not exist or that the caller does not see.",
		Handler:  s.getProjectDelivery,
		Resource: "delivery", Kind: kindReport,
		Query: projectDeliveryQuery{},
		Shape: routeShape{
			Status: http.StatusOK, Response: projectDeliveryResponse{},
			NoETag: "Its computed_at is the clock (getProjectDelivery), as its window's to is where the request names none.",
		},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, projectMissingRefusal,
			{Condition: apicode.ProjectTelemetryQueryInvalid, Code: apicode.InvalidQuery},
		},
	}
})
