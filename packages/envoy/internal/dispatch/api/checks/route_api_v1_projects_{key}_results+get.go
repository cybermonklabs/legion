package checks

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/projects/{key}/results",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "List spec-file check results at ?commit= (" + commitid.Words + ", else 400 INVALID_QUERY), filtered by ?check= when given. This includes historical results written by Dispatch's former CI-results reader, whose recorder includes recorder.read. The response {results, run_reads} also includes historical reads for that project and commit regardless of ?check=. Each result has {id, seq, kind, attestation}, newest sequence first. Each read has {repository, run_id, attempt, workflow_path, event, outcome, reason_code, reason, results, read_at}. The outcome is recorded, with the count of results, or refused, with its reason code and description. Reads sort newest first by read_at, then by run_id and attempt descending. A results token cannot read this route.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listSpecCheckResults(arg0, arg1)
	},

	Successor: core.SuccessorIs(http.MethodGet, "/projects/{key}/spec-check-results?commit={commit}"),

	Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: specCheckResults{}, Params: specCheckResultsQuery{},
	},
})
