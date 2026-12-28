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
	Description: "List spec-file check results at ?commit= (" + commitid.Words + ", else 400 INVALID_QUERY), filtered by ?check= when given. This includes historical results written by Dispatch's former CI-results reader, whose recorder includes recorder.read. The response {results, run_reads} also includes historical reads for that project and commit regardless of ?check=. Each result has {id, seq, kind, attestation}, newest sequence first. Each read has {repository, run_id, attempt, workflow_path, event, outcome, reason_code, reason, results, read_at}. The outcome is recorded, with the count of results, or refused, with its reason code and description. Reads sort newest first by read_at, then by run_id and attempt descending. A results token cannot read this route.",
	Handler:     (*server).listSpecCheckResults,

	Read: readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: specCheckResults{}, Params: specCheckResultsQuery{},
	},
})
