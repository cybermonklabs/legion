//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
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

// ListedAccountTokens mints a service token for the account that each caller kind with a service list
// names, for a server whose lists hold apitest's accounts.
func ListedAccountTokens(t *testing.T, issuer *apitest.ServiceTokenIssuer) map[core.CallerKind]string {
	t.Helper()
	return map[core.CallerKind]string{
		core.CallerProjectRepositoryReaderForTest: issuer.MintAs(t, apitest.ProjectRepositoryReader),
		core.CallerAccessAccountForTest:           issuer.MintAs(t, apitest.TourAccessAccount),
		core.CallerPrivacyStoreForTest:            issuer.MintAs(t, apitest.PrivacyTestStoreSubject),
	}
}

func AsOfProbe(route core.ApiRouteForTest, query string, accounts map[core.CallerKind]string) *http.Request {
	target := ReadOnlyProbePath(route.Pattern)
	if query != "" {
		target += "?" + query
	}
	request := httptest.NewRequest(route.Method, target, strings.NewReader(RouteProbeBody(route)))
	request.Header.Set("Content-Type", "application/json")
	switch route.Caller.Kind {
	case core.CallerProjectRepositoryReaderForTest, core.CallerAccessAccountForTest, core.CallerPrivacyStoreForTest:
		request.Header.Set("Authorization", "Bearer "+accounts[route.Caller.Kind])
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
