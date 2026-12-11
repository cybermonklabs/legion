package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/citarget"
)

var _ = declareRoute(routeDecl{
	Method:       http.MethodPost,
	Pattern:      "/api/v1/projects/{key}/ci-selections",
	Auth:         authAny,
	Description:  fmt.Sprintf("Append a complete selection snapshot: the tested graph's target universe and tags, the selector's reached targets, their explicit not_selected complement and the compared base. It is a results-only route beside the YAML-check route, POST /api/v1/projects/{key}/results. The verified GitHub Actions run supplies reporting identity and head: its token is verified, and Dispatch validates the tested tree and the compared base using the run's event and default-branch guards. Only ci.yaml's verified selection-report relay may send a snapshot, unchanged as its run's changes job uploaded it; changes itself may not send one (.github/ci-notes/ci.md#the-selection-report-relay says why, and how CI runs both jobs, their artifact and their re-runs). The snapshot must name its producing check run in producer.check_run_id. Dispatch maps the check run of the sender to its job through the committed workflow and compares it with selection-report, and that of the producer with changes, exactly; on a pull_request_review run of large-pr-lanes.yaml, whose check runs of ci.yaml's jobs start with the name of the job that calls ci.yaml and ' / ', the mapper removes that prefix first (checkrunjob.CalledName), so that call's relay and producer map to the same two jobs. Dispatch reads GitHub's GET /repos/{owner}/{repo}/actions/jobs/{id} with the producer's check-run id. Addressing a job by its check-run id relies on an equality GitHub does not document: the answer's check_run_url must name exactly the requested check run, or Dispatch refuses, with no fallback. That job record must name the relay's verified run and attempt at its check-run head. The snapshot's own words for its producer's job, run and attempt are never authority. Another sender, a missing job, a mismatched check-run URL, and another run, attempt, head or mapped job are each refused with a reason naming the cause, and nothing is stored. The stored header (ci_selection_reports.header) keeps the verified mapped job as producer_job and its check-run id as producer_check_run_id; its job, job_name and check_run_id still identify the relay, and run_id and run_attempt are shared by relay and producer after verification. The two producer fields are optional, so headers stored without them still read and older binaries ignore them. Overlap, duplicates, nonmembers and incomplete complements are refused atomically. The stored bound is %d selection reports per repository/commit across all configurations (citarget.MaxSelectionReports, whose comment records the producer inventory it was measured from). Crossing it refuses the entire batch atomically with 400 CAP_EXCEEDED, naming the bound's value and the commit, stores none of it, and in the same transaction leaves the commit's permanent overflow mark, which prevents its nonselection rows from authorizing a base. A direct head target report still decides, and retained failures still dominate. Missing reports or lane-held selected targets never authorize a base pass. Conflicting explicit bases are retained and establish no pass. ", citarget.MaxSelectionReports) + ciReportStoreDescription,
	Handler:      (*server).recordCISelection,
	WriteClass:   scopeProject,
	ResultsScope: true,
	Shape:        routeShape{Status: http.StatusCreated, Request: ciSelectionReportInput{}, Response: ciReportStored{}},
})
