//go:build testhooks

package testserver

import (
	"net/http/httptest"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func RefusedByTheGate(route core.ApiRouteForTest, response *httptest.ResponseRecorder) bool {
	refusal := apitest.GateRefusalOf(response)
	restricted, forbidden, _ := apirefusal.VersionPair(core.ApiRouteRefusalFormForTest(route), apicode.RestrictedMember)
	if route.Sight == core.SightProjectSettingsForTest && response.Code == forbidden && refusal.Code == restricted {
		return true
	}
	if route.Sight == core.SightPathForTest || route.Sight == core.SightProjectSettingsForTest {
		notFound, message := access.SightNotFoundForTest(route.ProjectOf, route.IDs)
		name, status, _ := apirefusal.VersionPair(core.ApiRouteRefusalFormForTest(route), notFound)
		return response.Code == status && refusal.Code == name && refusal.Error == message
	}
	return response.Code == forbidden && refusal.Code == restricted
}
