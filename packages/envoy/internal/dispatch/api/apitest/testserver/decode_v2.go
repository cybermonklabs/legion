//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func MadeUpV2Route(row core.RouteRowForTest) core.ApiRouteForTest {
	row.Versions = routing.OnlyV2
	return requestkit.MountRowForTest(row)[0]
}
