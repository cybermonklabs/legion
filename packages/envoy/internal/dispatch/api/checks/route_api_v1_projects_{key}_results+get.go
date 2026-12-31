package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/projects/{key}/results",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Every result of a check of the spec files at ?commit= (" + commitid.Words + ", else 400 INVALID_QUERY), of ?check= alone when given, whether a CI job wrote it with its results token (POST) or Dispatch's own read of a CI-results run of the project's default repository wrote it, whose recorder names that read (recorder.read), and every read Dispatch recorded of a CI-results run of the project at that commit, whatever ?check= says: {results, run_reads}. results: each {id, seq, kind, attestation}, newest first by seq, Dispatch's record order. run_reads: each {repository, run_id, attempt, workflow_path, event, outcome, reason_code, reason, results, read_at}, one read of one attempt of a run; outcome is recorded (the read wrote the run's results, results counting them) or refused (the run failed a condition of the read, which wrote none), reason_code and reason are a refusal's code and words and empty on a recorded read, and read_at is when Dispatch recorded the read; newest first by read_at, then the higher run_id, then the higher attempt; [] where Dispatch recorded no read. A results token is refused it.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).listSpecCheckResults(arg0, arg1)
	},

	Successor: core.SuccessorIs(http.MethodGet, "/projects/{key}/spec-check-results"),

	Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: specCheckResults{}, Params: specCheckResultsQuery{},
	},
})
