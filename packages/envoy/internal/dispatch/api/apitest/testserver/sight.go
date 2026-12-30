//go:build testhooks

package testserver

import (
	"net/http/httptest"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func RefusedByTheGate(route api.ApiRouteForTest, response *httptest.ResponseRecorder) bool {
	refusal := apitest.GateRefusalOf(response)
	restricted, forbidden, _ := api.CodePairForTest(route.Version, apicode.RestrictedMember)
	if route.Sight == api.SightProjectSettingsForTest && response.Code == forbidden && refusal.Code == restricted {
		return true
	}
	if route.Sight == api.SightPathForTest || route.Sight == api.SightProjectSettingsForTest {
		notFound, message := api.SightNotFoundForTest(route.ProjectOf, route.IDs)
		name, status, _ := api.CodePairForTest(route.Version, notFound)
		return response.Code == status && refusal.Code == name && refusal.Error == message
	}
	return response.Code == forbidden && refusal.Code == restricted
}

func (f *SightFixture) KeyedWrite(method, path, body, key, login string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	response := httptest.NewRecorder()
	f.Rig.Handler.ServeHTTP(response, request)
	return response
}
