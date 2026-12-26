package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/spec-check-run-reads", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Read:  readNoHistory,
		Description: fmt.Sprintf("Read the runs Dispatch recorded for a project's CI results at commit (40 lowercase hexadecimal characters, otherwise 400 INVALID_QUERY). "+
			"The items are the run_reads of GET /api/v1/projects/{key}/results at the same commit, in the same order: newest read_at first, "+
			"then higher run ID, then higher attempt, then repository. Outcome is recorded or refused. A refused read reports reason_code "+
			"and reason and counts no results. Pages hold items, total, limit and offset. Limit is 1 to %d, default %d. "+
			"A missing project answers 404 PROJECT_NOT_FOUND. A read-only token can read it and a results token receives 403 RESULTS_ONLY_TOKEN.",
			maxListLimit, defaultListLimit),
		Handler:  s.listSpecCheckRunReadsV2,
		Resource: "spec-check-run-reads", Kind: kindCollection,
		Query: specCheckRunReadsV2Query{},
		Shape: routeShape{Status: http.StatusOK, Response: page[model.SpecCheckRunRead]{}},
		Refusals: listRefusals(projectMissingRefusal,
			apicode.Refusal{Condition: apicode.ResultsReadCommitInvalid, Code: apicode.InvalidQuery}),
	}
})
