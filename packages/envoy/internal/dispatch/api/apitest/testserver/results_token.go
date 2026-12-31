//go:build testhooks

package testserver

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// token (apiRoute.ResultsScope, a route file's routeDecl.ResultsScope), which refuseLimitedToken
type LimitedToken struct {
	Kind        string
	Answer      func(jkt string) ciphertoken.Introspection
	Listed      func(core.ApiRouteForTest) bool
	Refusal     string
	ListAnswers map[string]apitest.LimitedAnswer
	Seed        func(t *testing.T, rig *BrokerTokenRig)
}

func (c *BrokerCaller) presentingProbe(t *testing.T, route core.ApiRouteForTest, token string) *http.Request {
	t.Helper()
	request := ReadOnlyWalkToken{Token: token}.Probe(t, c, route)
	row := sha256.Sum256([]byte(route.Method + " " + route.Pattern))
	request.Header.Set(contracts.IdempotencyKeyHeader, apitest.ReadOnlyProbeKey+"-"+hex.EncodeToString(row[:8]))
	return request
}

func WalkEveryChainWith(t *testing.T, token LimitedToken, register RegisterServer, table []core.ApiRouteForTest) {
	t.Helper()
	rig := NewBrokerTokenRigOn(t, TestServerOptions{TestHooks: true, Register: register})
	if token.Seed != nil {
		token.Seed(t, rig)
	}
	caller := NewBrokerCaller(t)
	const presented = "a-limited-token-walking-every-chain"
	rig.Broker.Says(presented, token.Answer(caller.Jkt))

	walked, listed, refusedV2, listedV2, hosted := 0, 0, 0, 0, 0
	for _, route := range table {
		name := route.Method + " " + route.Pattern
		if route.Version == core.ApiV2ForTest && token.Listed(route) {
			listedV2++
		}
		ran := 0
		route.Handler = func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusNoContent)
		}
		mux := http.NewServeMux()
		mux.Handle(name, api.ServerRouteHandlerForTest(rig.Served, route))
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, caller.presentingProbe(t, route, presented))
		if token.Listed(route) {
			listed++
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
			if route.Version == core.ApiV2ForTest {
				refusedV2++
			}
		}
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

	if mounted := len(api.ServerRouteIndexForTest(rig.Served)) + len(api.ServerRouteIndexV2ForTest(rig.Served)); walked == 0 || walked != mounted {
		t.Fatalf("walked %d rows, want every one of the %d the server mounts in both versions", walked, mounted)
	}
	if v2 := len(api.ServerRouteIndexV2ForTest(rig.Served)); refusedV2 != v2-listedV2 {
		t.Fatalf("%d /api/v2 rows refused %s, want %d mounted rows less the %d it may call (its list and the caller-introspection rows)", refusedV2, token.Kind, v2, listedV2)
	}
	if listed != len(token.ListAnswers) {
		t.Fatalf("%d rows state the mark of %s, want the %d the walk names an answer for (%v)", listed, token.Kind, len(token.ListAnswers), token.ListAnswers)
	}
	t.Logf("walked %d rows of the table (test hooks in) and GET %s with %s: %d listed, %d refused (%d of them /api/v2), every refusal %s but those of the %d hosted CI rows, which the hosted CI resolver refused",
		walked, core.LiveSocketPatternForTest, token.Kind, listed, walked-listed+1, refusedV2, token.Refusal, hosted)
}

func WalkTheMountedServerWith(t *testing.T, token LimitedToken, register RegisterServer, table []core.ApiRouteForTest) {
	t.Helper()
	rig := NewBrokerTokenRigOn(t, TestServerOptions{TestHooks: true, Register: register})
	if token.Seed != nil {
		token.Seed(t, rig)
	}
	caller := NewBrokerCaller(t)
	const presented = "a-limited-token-walking-the-mounted-server"
	rig.Broker.Says(presented, token.Answer(caller.Jkt))

	walked, hosted := 0, 0
	for _, route := range table {
		name := route.Method + " " + route.Pattern
		response := rig.Serve(caller.presentingProbe(t, route, presented))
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
		walked++
	}

	live := rig.Serve(caller.Presenting(t, http.MethodGet, core.LiveSocketPatternForTest, presented, nil))
	if why := apitest.NotTheGatesRefusal(live, token.Refusal, ""); why != "" {
		t.Errorf("GET %s %s for %s, want 403 %s", core.LiveSocketPatternForTest, why, token.Kind, token.Refusal)
	}
	room := "/ws/doc/00000000-0000-0000-0000-000000000001"
	if why := apitest.NotTheGatesRefusal(rig.Serve(caller.Presenting(t, http.MethodGet, room, presented, nil)), token.Refusal, ""); why != "" {
		t.Errorf("GET %s %s for %s, want 403 %s, as GET %s answers it", room, why, token.Kind, token.Refusal, core.LiveSocketPatternForTest)
	}

	if mounted := len(api.ServerRouteIndexForTest(rig.Served)) + len(api.ServerRouteIndexV2ForTest(rig.Served)); walked == 0 || walked != mounted {
		t.Fatalf("walked %d rows, want every one of the %d the server mounts in both versions", walked, mounted)
	}
	t.Logf("walked %d rows of the mounted table (test hooks in), %d of them hosted CI rows the hosted CI resolver refused, GET %s and GET /ws/doc/{room} with %s", walked, hosted, core.LiveSocketPatternForTest, token.Kind)
}
