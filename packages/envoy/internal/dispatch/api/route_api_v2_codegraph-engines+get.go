package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(base *core.Server) core.RouteRow {
	s := &server{Server: base}
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/codegraph-engines", Versions: core.OnlyV2,
		Caller: core.CallerRule{Kind: core.CallerAdminForAPI, Admins: core.AdminCodegraphOwner}, Sight: core.SightDeploymentForAPI, Read: core.ReadNoHistory,
		Description: "Read the registered CodeGraph engines in one scope. Use test=true for test engines.",
		Handler:     s.listCodegraphEngines, Resource: "codegraph-engines", Kind: core.KindSingletonForAPI,
		Query: codegraphScopeQuery{}, Shape: core.RouteShape{Status: http.StatusOK, Response: codegraphEngineList{}},
		Refusals: core.ListRefusals(access.AdminRequiredRefusal),
	}
})
