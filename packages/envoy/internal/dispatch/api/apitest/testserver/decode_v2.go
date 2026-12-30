//go:build testhooks

package testserver

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func MadeUpV2Route(row core.RouteRowForTest) core.ApiRouteForTest {
	row.Versions = core.OnlyV2ForTest
	return api.MountRowForTest(row)[0]
}

func RefusalCodeOf(err error) string {
	var refusal *core.ApiErrorForTest
	if errors.As(err, &refusal) {
		return core.ApiErrorCodeForTest(refusal).Name()
	}
	var unknown *api.QueryKeyUnknownErrorForTest
	if errors.As(err, &unknown) {
		return apicode.QueryKeyUnknown.Name()
	}
	return ""
}
