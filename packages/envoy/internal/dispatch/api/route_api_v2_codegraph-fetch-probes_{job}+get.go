package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
)

var _ = core.DeclareRow(func(base *core.Server) core.RouteRow {
	s := &server{Server: base}
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/codegraph-fetch-probes/{job}", Versions: core.OnlyV2,
		Caller: core.CallerRule{Kind: core.CallerAdminForAPI, Admins: core.AdminCodegraphOwner}, Sight: core.SightDeploymentForAPI, Read: core.ReadNoHistory,
		Description: "Read a test fetch probe by the Job name from its queue receipt.",
		Handler:     s.getCodegraphProbe, Resource: "codegraph-fetch-probes", Kind: core.KindItemForAPI, Key: "{job}",
		Shape: core.RouteShape{Status: http.StatusOK, Response: codegraphsched.ProbeStatus{}},
		Refusals: core.ListRefusals(access.AdminRequiredRefusal,
			apicode.Refusal{Condition: apicode.CodegraphRowMissing, Code: apicode.NotFound}),
	}
})
