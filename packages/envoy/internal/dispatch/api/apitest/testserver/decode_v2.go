//go:build testhooks

package testserver

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func MadeUpV2Route(row api.RouteRowForTest) api.ApiRouteForTest {
	row.Versions = api.OnlyV2ForTest
	return api.MountRowForTest(row)[0]
}

func RefusalCodeOf(err error) string {
	var refusal *api.ApiErrorForTest
	if errors.As(err, &refusal) {
		return api.ApiErrorCodeForTest(refusal).Name()
	}
	var unknown *api.QueryKeyUnknownErrorForTest
	if errors.As(err, &unknown) {
		return apicode.QueryKeyUnknown.Name()
	}
	return ""
}
