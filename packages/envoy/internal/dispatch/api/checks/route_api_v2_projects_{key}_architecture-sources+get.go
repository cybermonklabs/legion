package checks

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/architecture-sources", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  s.DeclaredRead("GET /api/v1/projects/{key}/architecture-sources"),
		Description: "A project's architecture sources, one per repository, in the order they were added: " +
			architectureSourceText + ". The project's component model is the sources' components together. limit 1 to " +
			"200 (default 50) and offset; no item for a project with no source. 404 " +
			"PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  (&Server{Server: s}).listProjectArchitectureSourcesV2,
		Resource: "architecture-sources", Kind: core.KindCollectionForAPI, Key: "{owner}/{repo}",
		Query:       architectureSourcesV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[model.ArchitectureSource]{}},
		Refusals:    core.ListRefusals(core.ProjectMissingRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
