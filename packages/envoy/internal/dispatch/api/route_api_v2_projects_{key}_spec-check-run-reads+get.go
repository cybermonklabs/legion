package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/spec-check-run-reads", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/projects/{key}/results"),
		Description: fmt.Sprintf("Every read Dispatch recorded of a CI-results run of the project at ?commit=, which is "+
			"required and is 40 lowercase hex characters (400 INVALID_QUERY), whatever its repository, run, attempt or "+
			"outcome: the run_reads GET /api/v1/projects/{key}/results answers at that commit, from the one statement both "+
			"versions read, in {items, total, limit, offset}. Each item is {repository, run_id, attempt, workflow_path, "+
			"event, outcome, reason_code, reason, results, read_at}, one read of one attempt of a run, as /api/v1 spells "+
			"it; outcome is recorded (the read wrote the run's results, results counting them) or refused (the run failed "+
			"a condition of the read, which wrote none), reason_code and reason are a refusal's code and words and empty "+
			"on a recorded read, and read_at is when Dispatch recorded the read. Newest first by read_at, then the higher "+
			"run_id, then the higher attempt, then by repository, the /api/v1 read's order. limit %d to %d (default %d) "+
			"and offset. 404 PROJECT_NOT_FOUND for a project that does not exist. A results token writes results and "+
			"reads none, so it is refused this route 403 RESULTS_ONLY_TOKEN; a read-only token reads it.",
			1, maxListLimit, defaultListLimit),
		Handler:  s.listSpecCheckRunReadsV2,
		Resource: "spec-check-run-reads", Kind: kindCollection,
		Query:    specCheckRunReadsV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[model.SpecCheckRunRead]{}},
		Refusals: listRefusals(projectMissingRefusal),
	}
})
