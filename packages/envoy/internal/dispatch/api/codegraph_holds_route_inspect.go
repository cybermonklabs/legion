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
		Method: http.MethodGet, Pattern: "/codegraph-test-hold-status", Versions: core.OnlyV2,
		Caller: core.CallerRule{Kind: core.CallerAdminForAPI, Admins: core.AdminCodegraphOwner}, Sight: core.SightDeploymentForAPI, Read: core.ReadNoHistory,
		Description: "Read a CodeGraph test hold's expiry and the object writers still draining.",
		Handler:     s.inspectCodegraphHold, Resource: "codegraph-test-hold-status", Kind: core.KindSingletonForAPI,
		Query: codegraphHoldQuery{}, Shape: core.RouteShape{Status: http.StatusOK, Response: codegraphsched.HoldStatus{}},
		Refusals: core.ListRefusals(access.AdminRequiredRefusal, codegraphTestBucketsRefusal,
			apicode.Refusal{Condition: apicode.CodegraphRowMissing, Code: apicode.NotFound}),
	}
})
