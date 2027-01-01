package checks

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/spec-sources", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Description: "A project's spec sources, the repositories whose approved spec of The Spec it holds, by " +
			"repository. limit 1 to 200 (default 50) and offset; no item for a project with no source. 404 " +
			"PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  (&Server{Server: s}).listProjectSpecSourcesV2,
		Resource: "spec-sources", Kind: routing.KindCollection, Key: "{owner}/{repo}",
		Query:       specSourcesV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[model.SpecSource]{}},
		Refusals:    core.ListRefusals(core.ProjectMissingRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
