//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func MadeUpV2Route(row core.RouteRowForTest) core.ApiRouteForTest {
	row.Versions = core.OnlyV2ForTest
	return api.MountRowForTest(row)[0]
}
