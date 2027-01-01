//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func DeclaredReads(declared []core.RouteDeclForTest) map[string]core.ReadEntryForTest {
	reads := map[string]core.ReadEntryForTest{}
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

func Declared(name string) core.RouteDeclForTest {
	if route, found := core.DeclaredRouteForTest(name); found {
		return route
	}
	return v2AnswersRows()[name]
}

func v2AnswersRows() map[string]core.RouteDeclForTest {
	rows := map[string]core.RouteDeclForTest{}
	for _, row := range api.ServerRouteRowsForTest((&api.ServerForTest{Server: &core.Server{}})) {
		if row.Method == http.MethodGet && row.Versions == core.OnlyV2ForTest && row.Read.AsOf == core.AsOfAnswersForTest {
			pattern := core.VersionPrefixForTest(core.ApiV2ForTest) + row.Pattern
			rows[row.Method+" "+pattern] = core.RouteDeclForTest{
				Method: row.Method, Pattern: pattern, Caller: row.Caller, Read: row.Read, AbsentFields: row.AbsentFields,
			}
		}
	}
	return rows
}

func RowAnswersAsOf(route core.ApiRouteForTest) bool {
	return route.Method == http.MethodGet && DeclaredClass(route).AsOf == core.AsOfAnswersForTest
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
		request = request.WithContext(context.WithValue(request.Context(), core.ResolvedCallerKeyForTest{}, coveredRepositoriesReader))
	case core.CallerExclusionRosterReaderForTest:
		request = request.WithContext(context.WithValue(request.Context(), core.ResolvedCallerKeyForTest{}, exclusionRosterReader))
	default:
		request.Header.Set(asTheRuleAdmits(route))
	}
	request.Header.Set(contracts.IdempotencyKeyHeader, apitest.ReadOnlyProbeKey)
	return request
}

var coveredRepositoriesReader = *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Service: new("system:serviceaccount:intake:intake"), Credential: core.ServiceAccountCredentialForTest}})

var exclusionRosterReader = *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Service: new(apitest.ExclusionRosterService), Credential: &model.Credential{
	ReadOnly: true, ProjectScope: ciphertoken.ProjectScopeNone, Session: apitest.ExclusionRosterService,
}}})
