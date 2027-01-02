//go:build testhooks

package testserver

import (
	"net/http/httptest"

	"github.com/cybermonklabs/legion/dispatch/internal/api/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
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
