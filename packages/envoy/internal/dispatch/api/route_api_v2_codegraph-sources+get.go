package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(base *core.Server) core.RouteRow {
	s := &server{Server: base}
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/codegraph-sources", Versions: core.OnlyV2,
		Caller: core.CallerRule{Kind: core.CallerAdminForAPI}, Sight: core.SightPathForAPI, Read: core.ReadNoHistory, ProjectOf: core.ProjectPathCodegraphOwner,
		Description: "Read the CodeGraph source list and its revision in one scope. Use test=true for the test list.",
		Handler:     s.listCodegraphSources, Resource: "codegraph-sources", Kind: core.KindSingletonForAPI,
		Query: codegraphScopeQuery{}, Shape: core.RouteShape{Status: http.StatusOK, Response: codegraphSourceList{}},
		Refusals: core.ListRefusals(adminRequiredRefusal, core.ProjectMissingRefusal),
	}
})
