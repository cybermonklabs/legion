//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func MadeUpV2Route(row api.RouteRowForTest) api.ApiRouteForTest {
	row.Versions = api.OnlyV2ForTest
	return api.MountRowForTest(row)[0]
}
