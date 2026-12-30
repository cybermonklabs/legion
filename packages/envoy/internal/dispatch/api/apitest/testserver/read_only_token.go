//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func ReadOnlyProbePath(pattern string) string {
	path := apitest.RouteProbePath(pattern)
	for _, name := range api.PatternWildcards(pattern) {
		path = strings.ReplaceAll(path, "{"+name+"}", "x")
		path = strings.ReplaceAll(path, "{"+name+"...}", "x")
	}
	return path
}

func (token ReadOnlyWalkToken) Presenting(t *testing.T, caller *BrokerCaller, method, path string, body any) *http.Request {
	t.Helper()
	if token.Personal {
		return apitest.BrokerRequest(t, method, path, body, "Bearer "+token.Token, "")
	}
	return caller.Presenting(t, method, path, token.Token, body)
}

func (token ReadOnlyWalkToken) Probe(t *testing.T, caller *BrokerCaller, route api.ApiRouteForTest) *http.Request {
	t.Helper()
	request := token.Presenting(t, caller, route.Method, ReadOnlyProbePath(route.Pattern), RouteProbePayload(route))
	if slices.Contains(api.PatternWildcards(route.Pattern), "session_id") {
		request.SetPathValue("session_id", apitest.RouteProbePath("{session_id}"))
	}
	request.Header.Set(contracts.IdempotencyKeyHeader, apitest.ReadOnlyProbeKey)
	return request
}

func ReadOnlyTable() []api.ApiRouteForTest {
	return api.ServerRoutesForTest((api.NewServerForTest(api.ServerFieldsForTest{Deps: api.Deps{TestHooksEnabled: true}})))
}

type ReadOnlyWalkToken struct {
	Name                      string
	Token                     string
	Cut                       string
	Actor                     model.Actor
	Credential                *model.Credential
	Personal                  bool
	ServesCoveredRepositories bool
}

func ReadOnlyPersonalTokens(t *testing.T, rig *BrokerTokenRig) []ReadOnlyWalkToken {
	t.Helper()
	tokens := make([]ReadOnlyWalkToken, 0, len(apitest.ReadOnlyPersonalTokenSets))
	for _, set := range apitest.ReadOnlyPersonalTokenSets {
		minted := rig.AsPerson(t, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": set.Name, "scopes": set.Scopes})
		if minted.Code != http.StatusCreated {
			t.Fatalf("mint %s: status=%d body=%s", set.Name, minted.Code, minted.Body.String())
		}
		token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
		actor, _, err := api.ServerOptionalActorForTest(rig.Served, apitest.BrokerRequest(t, http.MethodGet, "/api/v1/whoami", nil, "Bearer "+token, ""))
		if credential := actor.Credential; err != nil || credential == nil || !credential.ReadOnly || !credential.Cut.IsZero() ||
			slices.Contains(credential.Scopes, model.ScopeRead) ||
			credential.Holds(model.ScopePerson) != slices.Contains(set.Scopes, model.ScopePerson) {
			t.Fatalf("%s: Dispatch's credential is %+v (%v), want a read-only one with no cut, holding person exactly where the token does and never read",
				set.Name, credential, err)
		}
		tokens = append(tokens, ReadOnlyWalkToken{Name: set.Name, Token: token, Actor: actor, Credential: actor.Credential, Personal: true})
	}
	return tokens
}

func DeclaredClass(route api.ApiRouteForTest) api.ReadEntryForTest {
	if api.ApiRouteColumnsForTest(&route) {
		return declaredRowReads()[route.Method+" "+strings.TrimPrefix(route.Pattern, api.VersionPrefixForTest(route.Version))]
	}
	name := route.Method + " " + route.Pattern
	for _, declaration := range api.RouteRegistriesDeclarationsForTest(api.PackageRegistriesForTest()) {
		if declaration.Method+" "+declaration.Pattern == name ||
			(declaration.TestHook && declaration.Method+" "+api.TestHookV2PatternForTest(declaration.Pattern) == name) {
			return declaration.Read
		}
	}
	return api.ReadEntryForTest{}
}

var declaredRowReads = sync.OnceValue(func() map[string]api.ReadEntryForTest {
	reads := map[string]api.ReadEntryForTest{}
	for _, row := range api.ServerRouteRowsForTest((&api.ServerForTest{})) {
		reads[row.Method+" "+row.Pattern] = row.Read
	}
	return reads
})

func RegisterRefusalOf(t *testing.T, registries api.RouteRegistriesForTest) (refusal string) {
	t.Helper()
	defer func() {
		if recovered := recover(); recovered != nil {
			refusal, _ = recovered.(string)
			if refusal == "" {
				t.Fatalf("api.Register panicked with %v, want a refusal in words", recovered)
			}
		}
	}()
	api.RegisterWithForTest(http.NewServeMux(), t.Context(), api.Deps{AgentTokens: apitest.SharedAgentTokens(t, "agent-token")}, registries)
	return ""
}

func WithRouteRegistry(routes []api.RouteDeclForTest) api.RouteRegistriesForTest {
	fresh := *api.NewRouteRegistriesForTest(api.RouteRegistriesFieldsForTest{
		Api:      api.NewRouteRegistryForTest(api.RouteRegistryFieldsForTest{Module: api.RouteRegistryModuleForTest(api.ApiRegistryForTest), Defaults: (*api.RouteRegistryDefaultsForTest(api.ApiRegistryForTest)), Rows: api.RouteRegistryRowBuildersForTest(api.ApiRegistryForTest)}),
		V1Legacy: api.NewRouteRegistryForTest(api.RouteRegistryFieldsForTest{Module: api.RouteRegistryModuleForTest(api.V1LegacyRegistryForTest), Defaults: (*api.RouteRegistryDefaultsForTest(api.V1LegacyRegistryForTest))}),
	})
	for _, route := range routes {
		if route.TestHook {
			(*api.RouteRegistryDeclsForTest(api.RouteRegistriesApiForTest(&fresh))) = append((*api.RouteRegistryDeclsForTest(api.RouteRegistriesApiForTest(&fresh))), route)
		} else {
			(*api.RouteRegistryDeclsForTest(api.RouteRegistriesV1LegacyForTest(&fresh))) = append((*api.RouteRegistryDeclsForTest(api.RouteRegistriesV1LegacyForTest(&fresh))), route)
		}
	}
	return fresh
}

type MarkedStatements struct{ sentStatements }

func (m *MarkedStatements) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	m.Record(ctx, "insert into "+data.TableName.Sanitize()+" (copy from)")
	return ctx
}

func (m *MarkedStatements) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}
