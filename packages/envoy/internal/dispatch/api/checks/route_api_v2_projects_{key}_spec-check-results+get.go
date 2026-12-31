package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/spec-check-results", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: "Every result of a check of the spec files at ?commit= (required, " + commitid.Words + ", else 400 " +
			"INVALID_QUERY), of ?check= alone when given, whether a CI job wrote it with its results token (POST) or " +
			"Dispatch's own read of a CI-results run of the project's default repository wrote it, whose recorder names " +
			"that read (recorder.read). Each item is {id, seq, kind, attestation}, newest first by seq, Dispatch's record " +
			"order. limit 1 to 200 (default 50) and offset; no item for a commit with no result. GET " +
			"/api/v2/projects/{key}/spec-check-run-reads lists the reads of CI-results runs at the commit. 404 " +
			"PROJECT_NOT_FOUND for a project that does not exist. A results token is refused it.",
		Handler:  (&Server{Server: s}).listSpecCheckResultsV2,
		Resource: "spec-check-results", Kind: routing.KindCollection, Key: "{id}",
		Query:       specCheckResultsV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[model.SpecCheckResult]{}},
		Refusals:    core.ListRefusals(core.ProjectMissingRefusal, specReadCommitInvalidRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
