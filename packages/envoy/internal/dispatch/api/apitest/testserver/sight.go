//go:build testhooks

package testserver

import (
	"errors"
	"net/http/httptest"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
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
		var missing *apicode.Refused
		if !errors.As(core.SightRefusalForTest(route, refusal.Error[strings.LastIndex(refusal.Error, " ")+1:]), &missing) {
			return false
		}
		name, status, _ := apirefusal.VersionPair(core.ApiRouteRefusalFormForTest(route), missing.Code)
		return response.Code == status && refusal.Code == name && refusal.Error == missing.Error()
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
