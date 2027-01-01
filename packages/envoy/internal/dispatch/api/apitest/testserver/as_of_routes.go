//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	routes := append(api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})), MadeUpRoutes()...)
	for route := range core.AnsweringRoutes(routes) {
		if route.Method == http.MethodGet && route.Columns && route.Versions == core.OnlyV2ForTest && !route.AtSecondAddress() && route.Read.AsOf == core.AsOfAnswersForTest {
			rows[route.Method+" "+route.Pattern] = core.RouteDeclForTest{
				Method: route.Method, Pattern: route.Pattern, Caller: route.Caller, Read: route.Read, AbsentFields: route.AbsentFields,
			}
		}
	}
	return rows
}

// RowAnswersAsOf reports whether the declaration of route, or of one of its cases, answers a past
// time.
func RowAnswersAsOf(route core.ApiRouteForTest) bool {
	if route.HasCases() {
		return slices.ContainsFunc(route.Entries, func(entry core.CaseEntry) bool { return RowAnswersAsOf(entry.Route) })
	}
	return route.Method == http.MethodGet && DeclaredClass(route).AsOf == core.AsOfAnswersForTest
}

func AsOfProbe(route core.ApiRouteForTest, query, reader string) *http.Request {
	return asOfProbe(route, route.Method, ReadOnlyProbePath(route.Pattern), query, RouteProbeBody(route), reader)
}

// AsOfProbeAt is AsOfProbe sent to the address where table serves route (AtPublicAddress).
func AsOfProbeAt(t testing.TB, table []core.ApiRouteForTest, route core.ApiRouteForTest, query, reader string) *http.Request {
	t.Helper()
	asked := AtPublicAddress(t, table, route, ReadOnlyProbePath(route.Pattern), json.RawMessage(RouteProbeBody(route)))
	body, err := json.Marshal(asked.Body)
	if err != nil {
		t.Fatalf("encode the body of a request to %s: %v", asked.Target, err)
	}
	return asOfProbe(route, asked.Method, asked.Target, query, string(body), reader)
}

func asOfProbe(route core.ApiRouteForTest, method, target, query, body, reader string) *http.Request {
	switch {
	case query != "" && strings.Contains(target, "?"):
		target += "&" + query
	case query != "":
		target += "?" + query
	}
	request := httptest.NewRequest(method, target, strings.NewReader(body))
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
