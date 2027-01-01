//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

func MadeUpV2Route(row core.RouteRowForTest) core.ApiRouteForTest {
	row.Versions = core.OnlyV2ForTest
	return requestkit.MountRowForTest(row)[0]
}
