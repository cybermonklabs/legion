package api

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/projects/{key}/results",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Every result of a check of the spec files at ?commit= (" + commitid.Words + ", else 400 INVALID_QUERY), of ?check= alone when given, whether a CI job wrote it with its results token (POST) or Dispatch's own read of a CI-results run of the project's default repository wrote it, whose recorder names that read (recorder.read), and every read Dispatch recorded of a CI-results run of the project at that commit, whatever ?check= says: {results, run_reads}. results: each {id, seq, kind, attestation}, newest first by seq, Dispatch's record order. run_reads: each {repository, run_id, attempt, workflow_path, event, outcome, reason_code, reason, results, read_at}, one read of one attempt of a run; outcome is recorded (the read wrote the run's results, results counting them) or refused (the run failed a condition of the read, which wrote none), reason_code and reason are a refusal's code and words and empty on a recorded read, and read_at is when Dispatch recorded the read; newest first by read_at, then the higher run_id, then the higher attempt; [] where Dispatch recorded no read. A results token is refused it.",
	Handler:     (*server).listSpecCheckResults,
	// No Successor: a merge on main added this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.

	Read: readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: specCheckResults{}, Params: specCheckResultsQuery{},
	},
})
