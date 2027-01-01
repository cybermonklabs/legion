package checks

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/spec-check-results", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "Every result of a check of the spec files at ?commit= (required, " + commitid.Words + ", else 400 " +
			"INVALID_QUERY), of ?check= alone when given, whether a CI job wrote it with its results token (POST) or " +
			"Dispatch's former CI-results reader wrote it, whose recorder names the run it read (recorder.read). Each item is {id, seq, kind, attestation}, newest first by seq, Dispatch's record " +
			"order. limit 1 to 200 (default 50) and offset; no item for a commit with no result. GET " +
			"/api/v2/projects/{key}/spec-check-run-reads lists the reads of CI-results runs at the commit. 404 " +
			"PROJECT_NOT_FOUND for a project that does not exist. A results token is refused it.",
		Handler:  (&Server{Server: s}).listSpecCheckResultsV2,
		Resource: "spec-check-results", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:       specCheckResultsV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[model.SpecCheckResult]{}},
		Refusals:    core.ListRefusals(core.ProjectMissingRefusal, specReadCommitInvalidRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
