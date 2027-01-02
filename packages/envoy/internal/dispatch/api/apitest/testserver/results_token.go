//go:build testhooks

package testserver

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type LimitedToken struct {
	Kind        string
	Answer      func(jkt string) ciphertoken.Introspection
	Listed      func(core.ApiRouteForTest) bool
	Refusal     string
	ListAnswers map[string]apitest.LimitedAnswer
	Seed        func(t *testing.T, rig *BrokerTokenRig)
}

func (c *BrokerCaller) presentingProbe(t *testing.T, table []core.ApiRouteForTest, route core.ApiRouteForTest, token string) *http.Request {
	t.Helper()
	request := ReadOnlyWalkToken{Token: token}.Probe(t, c, table, route)
	method, pattern := route.CalledAddress()
	row := sha256.Sum256([]byte(method + " " + pattern + " " + route.Method + " " + route.Pattern))
	request.Header.Set(contracts.IdempotencyKeyHeader, apitest.ReadOnlyProbeKey+"-"+hex.EncodeToString(row[:8]))
	return request
}

func WalkEveryChainWith(t *testing.T, token LimitedToken, register RegisterServer, table []core.ApiRouteForTest, visit func(core.ApiRouteForTest)) {
	t.Helper()
	rig := NewBrokerTokenRigOn(t, TestServerOptions{TestHooks: true, Register: register})
	if token.Seed != nil {
		token.Seed(t, rig)
	}
	caller := NewBrokerCaller(t)
	const presented = "a-limited-token-walking-every-chain"
	rig.Broker.Says(presented, token.Answer(caller.Jkt))

	walked, refusedV2, listedV2, moreCases, hosted := 0, 0, 0, 0, 0
	listed, refused := map[string]bool{}, 0
	for _, route := range table {
		moreCases += max(0, len(route.Entries)-1)
	}
	for served, route := range ServedWithRows(table) {
		name := route.Method + " " + route.Pattern
		if route.Version == core.ApiV2ForTest && token.Listed(route) {
			listedV2++
		}
		ran := 0
		mux := http.NewServeMux()
		mux.Handle(served.Method+" "+served.Pattern, api.ServerRouteHandlerForTest(rig.Served, RunningInstead(served, func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusNoContent)
		})))
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, caller.presentingProbe(t, table, route, presented))
		if token.Listed(route) {
			listed[name] = true
			if _, known := token.ListAnswers[name]; !known {
				t.Errorf("%s is on the list of %s and the walk names no answer for it", name, token.Kind)
			}
			if ran != 1 || response.Code != http.StatusNoContent {
				t.Errorf("%s is on the list of %s, and its handler ran %d times (status=%d body=%s), want once",
					name, token.Kind, ran, response.Code, response.Body.String())
			}
		} else {
			if ran != 0 {
				t.Errorf("%s ran its handler %d times for %s, want none", name, ran, token.Kind)
			}
			if route.Caller.Kind == core.CallerHostedCI {
				hosted++
				if why := apitest.NotTheHostedCIResolversRefusal(response); why != "" {
					t.Errorf("%s %s for %s, want the hosted CI resolver's refusal, since a hosted CI route reads a GitHub-hosted job's Actions OIDC token alone", name, why, token.Kind)
				}
			} else if why := apitest.NotTheGatesRefusal(response, token.Refusal, ""); why != "" {
				t.Errorf("%s %s for %s, want 403 %s", name, why, token.Kind, token.Refusal)
			}
			refused++
			if route.Version == core.ApiV2ForTest {
				refusedV2++
			}
		}
		visit(route)
		walked++
	}

	room := "/ws/doc/00000000-0000-0000-0000-000000000001"
	for _, socket := range []struct {
		path  string
		chain func(http.HandlerFunc) http.Handler
	}{
		{core.LiveSocketPatternForTest, api.ServerLiveSocketHandlerFuncForTest(rig.Served)},
		{room, func(serve http.HandlerFunc) http.Handler {
			return api.ServerDocumentSocketHandlerForTest(rig.Served, apitest.SocketStandIn(serve))
		}},
	} {
		socketOpened := 0
		response := httptest.NewRecorder()
		socket.chain(func(http.ResponseWriter, *http.Request) { socketOpened++ }).ServeHTTP(response, caller.Presenting(t, http.MethodGet, socket.path, presented, nil))
		if socketOpened != 0 {
			t.Errorf("GET %s opened the socket %d times for %s, want none", socket.path, socketOpened, token.Kind)
		}
		if why := apitest.NotTheGatesRefusal(response, token.Refusal, ""); why != "" {
			t.Errorf("GET %s %s for %s, want 403 %s", socket.path, why, token.Kind, token.Refusal)
		}
	}

	if mounted := api.ServerMountedRoutesForTest(rig.Served); walked == 0 || walked != mounted+moreCases {
		t.Fatalf("walked %d rows, want every one of the %d the server mounts and the %d further cases of them", walked, mounted, moreCases)
	}
	if v2 := api.ServerMountedRoutesForTest(rig.Served) + moreCases - len(api.ServerRouteIndexForTest(rig.Served)); refusedV2 != v2-listedV2 {
		t.Fatalf("%d rows of version 2 refused %s, want %d mounted rows less the %d it may call (its list and the caller-introspection rows)", refusedV2, token.Kind, v2, listedV2)
	}
	if len(listed) != len(token.ListAnswers) {
		t.Fatalf("%d rows state the mark of %s, want the %d the walk names an answer for (%v)", len(listed), token.Kind, len(token.ListAnswers), token.ListAnswers)
	}
	t.Logf("walked %d rows of the table (test hooks in) and GET %s with %s: %d listed, %d refused (%d of them /api/v2), every refusal %s but those of the %d hosted CI rows, which the hosted CI resolver refused",
		walked, core.LiveSocketPatternForTest, token.Kind, len(listed), refused+1, refusedV2, token.Refusal, hosted)
}

func WalkTheMountedServerWith(t *testing.T, token LimitedToken, register RegisterServer, table []core.ApiRouteForTest, visit func(core.ApiRouteForTest)) {
	t.Helper()
	rig := NewBrokerTokenRigOn(t, TestServerOptions{TestHooks: true, Register: register})
	if token.Seed != nil {
		token.Seed(t, rig)
	}
	caller := NewBrokerCaller(t)
	const presented = "a-limited-token-walking-the-mounted-server"
	rig.Broker.Says(presented, token.Answer(caller.Jkt))

	walked, hosted := map[string]bool{}, 0
	for served, route := range ServedWithRows(table) {
		name := route.Method + " " + route.Pattern
		response := rig.Serve(caller.presentingProbe(t, table, route, presented))
		if !token.Listed(route) && route.Caller.Kind == core.CallerHostedCI {
			hosted++
			if why := apitest.NotTheHostedCIResolversRefusal(response); why != "" {
				t.Errorf("%s %s for %s, want the hosted CI resolver's refusal, since a hosted CI route reads a GitHub-hosted job's Actions OIDC token alone", name, why, token.Kind)
			}
		} else if !token.Listed(route) {
			if why := apitest.NotTheGatesRefusal(response, token.Refusal, ""); why != "" {
				t.Errorf("%s %s for %s, want 403 %s", name, why, token.Kind, token.Refusal)
			}
		} else if want, known := token.ListAnswers[name]; !known {
			t.Errorf("%s is on the list of %s and the walk says nothing of what it answers", name, token.Kind)
		} else if response.Code != want.Status || (want.Code != "" && apitest.GateRefusalOf(response).Code != want.Code) {
			t.Errorf("%s answered %s %d %s, want its handler's %d %s", name, token.Kind, response.Code, response.Body.String(), want.Status, want.Code)
		}
		visit(route)
		walked[served.Method+" "+served.Pattern] = true
	}

	live := rig.Serve(caller.Presenting(t, http.MethodGet, core.LiveSocketPatternForTest, presented, nil))
	if why := apitest.NotTheGatesRefusal(live, token.Refusal, ""); why != "" {
		t.Errorf("GET %s %s for %s, want 403 %s", core.LiveSocketPatternForTest, why, token.Kind, token.Refusal)
	}
	room := "/ws/doc/00000000-0000-0000-0000-000000000001"
	if why := apitest.NotTheGatesRefusal(rig.Serve(caller.Presenting(t, http.MethodGet, room, presented, nil)), token.Refusal, ""); why != "" {
		t.Errorf("GET %s %s for %s, want 403 %s, as GET %s answers it", room, why, token.Kind, token.Refusal, core.LiveSocketPatternForTest)
	}

	if mounted := api.ServerMountedRoutesForTest(rig.Served); len(walked) == 0 || len(walked) != mounted {
		t.Fatalf("walked %d rows, want every one of the %d the server mounts", len(walked), mounted)
	}
	t.Logf("walked %d rows of the mounted table (test hooks in), %d of them hosted CI rows the hosted CI resolver refused, GET %s and GET /ws/doc/{room} with %s", len(walked), hosted, core.LiveSocketPatternForTest, token.Kind)
}
