package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
)

var _ = core.DeclareRow(func(base *core.Server) core.RouteRow {
	s := &server{Server: base}
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/codegraph-fetch-probes/{job}", Versions: core.OnlyV2,
		Caller: core.CallerRule{Kind: core.CallerAdminForAPI}, Sight: core.SightPathForAPI, Read: core.ReadNoHistory, ProjectOf: core.ProjectPathCodegraphOwner,
		Description: "Read a test fetch probe by the Job name from its queue receipt.",
		Handler:     s.getCodegraphProbe, Resource: "codegraph-fetch-probes", Kind: core.KindItemForAPI, Key: "{job}",
		Shape: core.RouteShape{Status: http.StatusOK, Response: codegraphsched.ProbeStatus{}},
		Refusals: core.ListRefusals(adminRequiredRefusal, core.ProjectMissingRefusal,
			apicode.Refusal{Condition: apicode.CodegraphRowMissing, Code: apicode.NotFound}),
	}
})
