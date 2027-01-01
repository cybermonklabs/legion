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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func ReadOnlyProbePath(pattern string) string {
	path := apitest.RouteProbePath(pattern)
	for _, name := range routing.PatternWildcards(pattern) {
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

// Probe asks for route where table serves it (AtPublicAddress).
func (token ReadOnlyWalkToken) Probe(t *testing.T, caller *BrokerCaller, table []core.ApiRouteForTest, route core.ApiRouteForTest) *http.Request {
	t.Helper()
	asked := AtPublicAddress(t, table, route, ReadOnlyProbePath(route.Pattern), RouteProbePayload(route))
	request := token.Presenting(t, caller, asked.Method, asked.Target, asked.Body)
	if slices.Contains(routing.PatternWildcards(route.Pattern), "session_id") {
		request.SetPathValue("session_id", apitest.RouteProbePath("{session_id}"))
	}
	request.Header.Set(contracts.IdempotencyKeyHeader, apitest.ReadOnlyProbeKey)
	return request
}

// ServedRoutes is the routes the server mounts, composed or package api's alone. It takes a row of
// package api from the server itself, since the composition binds it to a server with no state.
func ServedRoutes(served *api.ServerForTest) []core.ApiRouteForTest {
	table := api.ServerRoutesForTest(served)
	composed := api.ServerDepsForTest(served).Routes
	if composed == nil {
		return table
	}
	own := make(map[string]core.ApiRouteForTest, len(table))
	for _, route := range table {
		own[route.Method+" "+route.Pattern] = route
	}
	routes := make([]core.ApiRouteForTest, len(composed))
	for index, module := range composed {
		route, held := own[module.Method()+" "+module.Pattern()]
		if !held {
			route = module.Route
		}
		routes[index] = route
	}
	return routes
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

// DeclaredClass is the read class that the declaration of route states. It panics for a route with
// cases, whose entries each state their own.
func DeclaredClass(route core.ApiRouteForTest) routing.Read {
	if route.HasCases() {
		panic(route.Method + " " + route.Pattern + " states no read class: ask its entries (core.RoutesAndEntries)")
	}
	if route.Ref.NamesOperation() {
		return route.Read
	}
	if core.ApiRouteColumnsForTest(&route) {
		return declaredRowReads()[route.RowAddress().Method+" "+route.RowAddress().Pattern]
	}
	name := route.Method + " " + route.Pattern
	for _, declaration := range core.RouteRegistriesDeclarationsForTest(core.PackageRegistriesForTest()) {
		if declaration.Method+" "+declaration.Pattern == name ||
			(declaration.TestHook && declaration.Method+" "+issues.TestHookV2PatternForTest(declaration.Pattern) == name) {
			return declaration.Read
		}
	}
	return routing.Read{}
}

var declaredRowReads = sync.OnceValue(func() map[string]routing.Read {
	reads := map[string]routing.Read{}
	rows := api.ServerRouteRowsForTest((&api.ServerForTest{Server: &core.Server{}}))
	for _, build := range MadeUpCases() {
		rows = append(rows, build(&core.Server{}))
	}
	for _, row := range rows {
		stated := row.EntriesOfCases()
		if !row.HasCases() {
			stated = append(stated, row)
		}
		for _, one := range stated {
			reads[one.Method+" "+one.Pattern] = one.Read
		}
	}
	return reads
})

func RegisterRefusalOf(t *testing.T, registries core.RouteRegistriesForTest) (refusal string) {
	t.Helper()
	defer func() {
		if recovered := recover(); recovered != nil {
			refusal, _ = recovered.(string)
			if refusal == "" {
				t.Fatalf("api.Register panicked with %v, want a refusal in words", recovered)
			}
		}
	}()
	api.RegisterWithForTest(http.NewServeMux(), t.Context(), core.Deps{AgentTokens: apitest.SharedAgentTokens(t, "agent-token")}, registries)
	return ""
}

func WithRouteRegistry(routes []core.RouteDeclForTest) core.RouteRegistriesForTest {
	fresh := *core.NewRouteRegistriesForTest(core.RouteRegistriesFieldsForTest{
		Api:      core.NewRouteRegistryForTest(core.RouteRegistryFieldsForTest{Module: core.RouteRegistryModuleForTest(core.ApiRegistryForTest), Defaults: (*core.RouteRegistryDefaultsForTest(core.ApiRegistryForTest)), Rows: core.RouteRegistryRowBuildersForTest(core.ApiRegistryForTest)}),
		V1Legacy: core.NewRouteRegistryForTest(core.RouteRegistryFieldsForTest{Module: core.RouteRegistryModuleForTest(core.V1LegacyRegistryForTest), Defaults: (*core.RouteRegistryDefaultsForTest(core.V1LegacyRegistryForTest))}),
	})
	for _, route := range routes {
		if route.TestHook {
			(*core.RouteRegistryDeclsForTest(core.RouteRegistriesApiForTest(&fresh))) = append((*core.RouteRegistryDeclsForTest(core.RouteRegistriesApiForTest(&fresh))), route)
		} else {
			(*core.RouteRegistryDeclsForTest(core.RouteRegistriesV1LegacyForTest(&fresh))) = append((*core.RouteRegistryDeclsForTest(core.RouteRegistriesV1LegacyForTest(&fresh))), route)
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
