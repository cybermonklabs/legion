package checks

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/spec-check-run-reads", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "Every read Dispatch recorded of a CI-results run of the project at ?commit= (required, " + commitid.Words +
			", else 400 INVALID_QUERY). Each item is {repository, run_id, attempt, workflow_path, event, outcome, " +
			"reason_code, reason, results, read_at}, one read of one attempt of a run; outcome is recorded (the read wrote " +
			"the run's results, results counting them) or refused (the run failed a condition of the read, which wrote " +
			"none), reason_code and reason are a refusal's code and words and empty on a recorded read, and read_at is " +
			"when Dispatch recorded the read; newest first by read_at, then the higher run_id, then the higher attempt, " +
			"then by repository. limit 1 to 200 (default 50) and offset; no item where Dispatch recorded no read. GET " +
			"/api/v2/projects/{key}/spec-check-results lists the results at the commit. 404 PROJECT_NOT_FOUND for a " +
			"project that does not exist. A results token is refused it.",
		Handler:  (&Server{Server: s}).listSpecCheckRunReadsV2,
		Resource: "spec-check-run-reads", Kind: core.KindCollectionForAPI,
		Query:       specCheckRunReadsV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[model.SpecCheckRunRead]{}},
		Refusals:    core.ListRefusals(core.ProjectMissingRefusal, specReadCommitInvalidRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
