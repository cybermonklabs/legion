package issues

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
)

func ProjectPipelineRoute(handler http.HandlerFunc) apiroute.Row {
	return apiroute.Row{
		Method: http.MethodGet, Pattern: "/projects/{key}/pipeline", Auth: apiroute.AuthAny, Versions: apiroute.OnlyV2,
		Sight: apiroute.SightPath,
		Read:  apiroute.ReadNoHistory,
		Description: fmt.Sprintf("A project's Pipeline numbers over the %d UTC days ending on at's day (at RFC3339, default now; "+
			"days lists them, YYYY-MM-DD, oldest first), each as the telemetry store's views compute it, which Dispatch "+
			"serves as it reads it and computes none of; it picks and orders rows only. ci_runs: the workflow runs of the "+
			"project's repositories started in the shown days, for each repository, workflow and event a row for each day "+
			"and one for the whole of them (period day or window: runs, success, failure, cancelled, success_rate, p50 and p90 "+
			"minutes; events.project_ci_runs). slowest_jobs: the %d jobs over the shown days with the highest p50_minutes, "+
			"highest first, a job with no timed result left out (events.project_ci_jobs). failing_jobs: the jobs "+
			"that completed in the 24 hours before at with at least one failure, most failures first, each with "+
			"last_failed_at and last_failed_run_id. lead_times: the pull requests credited to the project's issues that "+
			"merged in the shown days, opened to merged, a row for each merge day and one for the whole of them "+
			"(events.project_lead_times). telemetry says whether the store was read: state configured with a null note; "+
			"not_configured with the note \"telemetry not configured\" on a deployment with no telemetry reader; failed with "+
			"the note \"telemetry read failed: \" and the read's error. Every list is empty unless it is configured. "+
			"400 INVALID_QUERY for an at that is no RFC3339 time; 404 PROJECT_NOT_FOUND for a project that does not exist "+
			"or that the caller does not see.", projectPipelineDays, projectPipelineSlowestJobs),
		Handler:  handler,
		Resource: "pipeline", Kind: apiroute.KindReport,
		Query: ProjectPipelineQuery{},
		Shape: apiroute.Shape{
			Status: http.StatusOK, Response: projectPipelineResponse{},
			NoETag: "Its computed_at is the clock (getProjectPipeline), as its at is where the request names none.",
		},
		Refusals: []apicode.Refusal{
			{Condition: apicode.ProjectTelemetryQueryInvalid, Code: apicode.InvalidQuery},
		},
	}
}
