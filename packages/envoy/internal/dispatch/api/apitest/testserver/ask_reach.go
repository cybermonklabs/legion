//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type AskReachRead struct {
	Claimant    *string `json:"claimant"`
	Route       *string `json:"route"`
	RouteStatus *string `json:"route_status"`
	RouteHolder *string `json:"route_holder"`
}

func (reach AskReachRead) String() string {
	return "claimant=" + apitest.DescribeOptionalString(reach.Claimant) + " route=" + apitest.DescribeOptionalString(reach.Route) +
		" route_status=" + apitest.DescribeOptionalString(reach.RouteStatus) +
		" route_holder=" + apitest.DescribeOptionalString(reach.RouteHolder)
}

func (reach AskReachRead) Matches(want AskReachRead) bool {
	return core.StringPointersEqualForTest(reach.Claimant, want.Claimant) && core.StringPointersEqualForTest(reach.Route, want.Route) &&
		core.StringPointersEqualForTest(reach.RouteStatus, want.RouteStatus) &&
		core.StringPointersEqualForTest(reach.RouteHolder, want.RouteHolder)
}
