//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

func MadeUpV2Route(row core.RouteRowForTest) core.ApiRouteForTest {
	row.Versions = core.OnlyV2ForTest
	return requestkit.MountRowForTest(row)[0]
}
