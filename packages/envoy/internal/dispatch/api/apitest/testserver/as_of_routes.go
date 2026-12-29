//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func DeclaredReads(declared []api.RouteDeclForTest) map[string]api.ReadEntryForTest {
	reads := map[string]api.ReadEntryForTest{}
	for _, route := range declared {
		if route.Method == http.MethodGet {
			reads[route.Method+" "+route.Pattern] = route.Read
		}
	}
	for name, route := range v2AnswersRows() {
		reads[name] = route.Read
	}
	return reads
}

func Declared(name string) api.RouteDeclForTest {
	if route, found := api.DeclaredRouteForTest(name); found {
		return route
	}
	return v2AnswersRows()[name]
}

func v2AnswersRows() map[string]api.RouteDeclForTest {
	rows := map[string]api.RouteDeclForTest{}
	for _, row := range api.ServerRouteRowsForTest((&api.ServerForTest{})) {
		if row.Method == http.MethodGet && row.Versions == api.OnlyV2ForTest && row.Read.AsOf == api.AsOfAnswersForTest {
			pattern := api.VersionPrefixForTest(api.ApiV2ForTest) + row.Pattern
			rows[row.Method+" "+pattern] = api.RouteDeclForTest{
				Method: row.Method, Pattern: pattern, Caller: row.Caller, Read: row.Read, AbsentFields: row.AbsentFields,
			}
		}
	}
	return rows
}

func RowAnswersAsOf(route api.ApiRouteForTest) bool {
	return route.Method == http.MethodGet && DeclaredClass(route).AsOf == api.AsOfAnswersForTest
}

func AsOfProbe(route api.ApiRouteForTest, query, reader string) *http.Request {
	target := ReadOnlyProbePath(route.Pattern)
	if query != "" {
		target += "?" + query
	}
	request := httptest.NewRequest(route.Method, target, strings.NewReader(RouteProbeBody(route)))
	request.Header.Set("Content-Type", "application/json")
	switch route.Caller.Kind {
	case api.CallerProjectRepositoryReaderForTest:
		request.Header.Set("Authorization", "Bearer "+reader)
	case api.CallerServiceAloneForTest:
		request = request.WithContext(context.WithValue(request.Context(), api.ResolvedCallerKeyForTest{}, CoveredRepositoriesReader))
	case api.CallerExclusionRosterReaderForTest:
		request = request.WithContext(context.WithValue(request.Context(), api.ResolvedCallerKeyForTest{}, exclusionRosterReader))
	default:
		request.Header.Set(asTheRuleAdmits(route))
	}
	request.Header.Set(contracts.IdempotencyKeyHeader, apitest.ReadOnlyProbeKey)
	return request
}

var CoveredRepositoriesReader = *api.NewResolvedCallerForTest(api.ResolvedCallerFieldsForTest{Actor: model.Actor{Service: new("system:serviceaccount:intake:intake"), Credential: api.ServiceAccountCredentialForTest}})

var exclusionRosterReader = *api.NewResolvedCallerForTest(api.ResolvedCallerFieldsForTest{Actor: model.Actor{Service: new(apitest.ExclusionRosterService), Credential: &model.Credential{
	ReadOnly: true, ProjectScope: ciphertoken.ProjectScopeNone, Session: apitest.ExclusionRosterService,
}}})
