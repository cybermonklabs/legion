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

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func RowAnswersAsOf(route core.ApiRouteForTest) bool {
	if route.HasCases() {
		return slices.ContainsFunc(route.Entries, func(entry core.CaseEntry) bool { return RowAnswersAsOf(entry.Route) })
	}
	return route.Method == http.MethodGet && route.Read.AsOf == core.AsOfAnswersForTest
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
	case core.CallerBoxSessionForTest:
		request = request.WithContext(context.WithValue(request.Context(), core.ResolvedCallerKeyForTest{}, movingBoxSession))
	case core.CallerSessionMoveConsumerForTest:
		request = request.WithContext(context.WithValue(request.Context(), core.ResolvedCallerKeyForTest{}, sessionMoveWatch))
	default:
		request.Header.Set(asTheRuleAdmits(route))
	}
	request.Header.Set(contracts.IdempotencyKeyHeader, apitest.ReadOnlyProbeKey)
	return request
}

var coveredRepositoriesReader = *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Service: new("system:serviceaccount:intake:intake"), Credential: core.ServiceAccountCredentialForTest}})

var exclusionRosterReader = *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Service: new(apitest.ExclusionRosterService), Credential: &model.Credential{
	ReadOnly: true, ProjectScope: cipheroauth.ProjectScopeNone, Session: apitest.ExclusionRosterService,
}}})

var movingBoxSession = *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "session", ID: "s-moving", Owner: new("alice@example.com"), Proven: true, Credential: &model.Credential{
	Session: "s-moving", Scopes: []string{model.ScopePerson}, BoxMachine: "box-1",
}}})

var sessionMoveWatch = *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Service: new(apitest.SessionMoveWatch), Credential: core.ServiceAccountCredentialForTest}})
