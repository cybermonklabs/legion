//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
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
	return api.StringPointersEqualForTest(reach.Claimant, want.Claimant) && api.StringPointersEqualForTest(reach.Route, want.Route) &&
		api.StringPointersEqualForTest(reach.RouteStatus, want.RouteStatus) &&
		api.StringPointersEqualForTest(reach.RouteHolder, want.RouteHolder)
}
