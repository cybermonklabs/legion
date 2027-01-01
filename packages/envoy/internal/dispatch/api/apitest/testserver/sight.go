//go:build testhooks

package testserver

import (
	"net/http/httptest"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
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

func (f *SightFixture) KeyedWrite(method, path, body, key, login string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	response := httptest.NewRecorder()
	f.Rig.Handler.ServeHTTP(response, request)
	return response
}
