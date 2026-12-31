//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func RowAnswersAsOf(route core.ApiRouteForTest) bool {
	return route.Method == http.MethodGet && route.Read.AsOf == core.AsOfAnswersForTest
}

func AsOfProbe(route core.ApiRouteForTest, query, reader string) *http.Request {
	target := ReadOnlyProbePath(route.Pattern)
	if query != "" {
		target += "?" + query
	}
	request := httptest.NewRequest(route.Method, target, strings.NewReader(RouteProbeBody(route)))
	request.Header.Set("Content-Type", "application/json")
	switch route.Caller.Kind {
	case core.CallerProjectRepositoryReaderForTest:
		request.Header.Set("Authorization", "Bearer "+reader)
	case core.CallerServiceAloneForTest:
		request = request.WithContext(context.WithValue(request.Context(), core.ResolvedCallerKeyForTest{}, CoveredRepositoriesReader))
	case core.CallerExclusionRosterReaderForTest:
		request = request.WithContext(context.WithValue(request.Context(), core.ResolvedCallerKeyForTest{}, exclusionRosterReader))
	default:
		request.Header.Set(asTheRuleAdmits(route))
	}
	request.Header.Set(contracts.IdempotencyKeyHeader, apitest.ReadOnlyProbeKey)
	return request
}

var CoveredRepositoriesReader = *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Service: new("system:serviceaccount:intake:intake"), Credential: core.ServiceAccountCredentialForTest}})

var exclusionRosterReader = *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Service: new(apitest.ExclusionRosterService), Credential: &model.Credential{
	ReadOnly: true, ProjectScope: ciphertoken.ProjectScopeNone, Session: apitest.ExclusionRosterService,
}}})
