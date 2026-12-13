package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

var delegationOperationRows = map[string]bool{
	"POST /api/v1/issues/{key}/comments":   true,
	"POST /api/v2/issues/{key}/comments":   true,
	"POST /api/v1/artifacts/{id}/comments": true,
	"POST /api/v2/artifacts/{id}/comments": true,
	"POST /api/v1/comments/{id}/reply":     true,
	"POST /api/v2/comments/{id}/replies":   true,
	"POST /api/v1/issues/{key}/messages":   true,
	"POST /api/v2/issues/{key}/messages":   true,
	"POST /api/v1/messages/{id}/reply":     true,
	"POST /api/v2/messages/{id}/replies":   true,
	"POST /api/v1/comments/{id}/resolve":   true,
	"PUT /api/v2/comments/{id}/state":      true,
}

var delegationComputationRows = map[string]bool{
	"POST /api/v1/markdown/round-trip":             true,
	"POST /api/v2/markdown-round-trips":            true,
	"POST /api/v1/markdown/file-round-trip":        true,
	"POST /api/v2/markdown-file-round-trips":       true,
	"POST /api/v1/projects/{key}/related":          true,
	"POST /api/v2/projects/{key}/related-searches": true,
}

func delegationInventoryRead(route apiRoute) bool {
	read := declaredClass(route)
	return route.Method == http.MethodGet && read.Writes == readWritesNothing
}

func delegationInventoryNeedsScope(route apiRoute) bool {
	if len(route.OAuthScopes) != 0 {
		return true
	}
	for _, rule := range route.Authorities {
		if rule.holdsFor(&v2Request{}) && len(rule.Scopes) != 0 {
			return true
		}
	}
	return false
}

func delegationInventoryProbe(t *testing.T, caller *brokerCaller, route apiRoute, scene delegationScene, token, key string) *http.Request {
	t.Helper()
	path := readOnlyProbePath(route.Pattern)
	body := json.RawMessage(routeProbeBody(route))
	if delegationOperationRows[route.Method+" "+route.Pattern] || delegationComputationRows[route.Method+" "+route.Pattern] {
		path = strings.ReplaceAll(path, "TEST-1", scene.issue)
		path = strings.ReplaceAll(path, "/projects/TEST", "/projects/ACME")
		path = strings.ReplaceAll(path, "/artifacts/00000000-0000-0000-0000-000000000001", "/artifacts/"+scene.document)
		path = strings.ReplaceAll(path, "/comments/00000000-0000-0000-0000-000000000001", "/comments/"+scene.mentioned)
		path = strings.ReplaceAll(path, "/messages/00000000-0000-0000-0000-000000000001", "/messages/"+scene.delivered)
		switch {
		case strings.HasSuffix(route.Pattern, "/state"):
			body = json.RawMessage(`{"state":"resolved"}`)
		case strings.HasSuffix(route.Pattern, "/resolve"):
			body = json.RawMessage(`{}`)
		case strings.HasSuffix(route.Pattern, "/reply"), strings.HasSuffix(route.Pattern, "/replies"):
			body = json.RawMessage(`{"attempt":1,"body":"A text reply."}`)
		case delegationComputationRows[route.Method+" "+route.Pattern]:
			body = json.RawMessage(`{}`)
		default:
			body = json.RawMessage(`{"body":"Text alone."}`)
		}
	}
	request := caller.presenting(t, route.Method, path, token, body)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	return request
}

func TestDelegationPolicyInventory(t *testing.T) {
	t.Parallel()
	listenerURL, sends := delegationListener(t, nil)
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true, envoyURL: listenerURL}, serveDelegationForTest)
	caller := newBrokerCaller(t)
	const token = "delegation-policy-population"
	rig.broker.SaysRaw(token, delegationWireAnswer(t, caller.jkt, "s1"))
	project := seedProject(t, rig, "ACME", "Delegated answer inventory")
	api := &delegationAPIRig{brokerTokenRig: rig, caller: caller, token: token, subject: "s1", person: "alice", sends: sends}
	scene := api.scene(t, project)
	t.Run("ordinary-token-regression", func(t *testing.T) {
		const ordinary = "ordinary-inventory-control"
		answer := liveNamedToken(caller.jkt)
		answer.Session, answer.Projects, answer.Scope = "s1", []string{"ACME"}, ""
		rig.broker.Says(ordinary, answer)
		for _, route := range readOnlyTable() {
			name := route.Method + " " + route.Pattern
			if name != "GET /api/v1/whoami" && name != "POST /api/v1/issues/{key}/comments" {
				continue
			}
			ran := 0
			route.Handler = func(w http.ResponseWriter, _ *http.Request) {
				ran++
				w.WriteHeader(http.StatusNoContent)
			}
			mux := http.NewServeMux()
			mux.Handle(name, rig.served.routeHandler(route))
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, delegationInventoryProbe(t, caller, route, scene, ordinary, "ordinary-control-"+route.Method))
			if response.Code != http.StatusNoContent || ran != 1 {
				t.Fatalf("%s ordinary control = %d %s, ran=%d; want sentinel once", name, response.Code, response.Body.String(), ran)
			}
		}
	})

	walked, reads, computations, operations, writingGETs, refusedV2 := 0, 0, 0, 0, 0, 0
	for index, route := range readOnlyTable() {
		name := route.Method + " " + route.Pattern
		t.Run(name, func(t *testing.T) {
			admitted := route.CallerIntrospection || delegationInventoryRead(route) || delegationComputationRows[name] || delegationOperationRows[name]
			if delegationInventoryRead(route) {
				reads++
			}
			if delegationComputationRows[name] {
				computations++
			}
			if delegationOperationRows[name] {
				operations++
			}
			if route.Method == http.MethodGet && declaredClass(route).Writes == readWritesState {
				writingGETs++
			}
			key := fmt.Sprintf("delegation-inventory-%d", index)
			beforeKeys := delegationKeyCount(t, rig.database, key)
			ran := 0
			probeRoute := route
			probeRoute.Handler = func(w http.ResponseWriter, _ *http.Request) {
				ran++
				w.WriteHeader(http.StatusNoContent)
			}
			response := httptest.NewRecorder()
			probe := delegationInventoryProbe(t, caller, route, scene, token, key)
			if delegationOperationRows[name] || delegationComputationRows[name] {
				mux := http.NewServeMux()
				mux.Handle(name, rig.served.routeHandler(probeRoute))
				mux.ServeHTTP(response, probe)
			} else {
				rig.served.routeHandler(probeRoute).ServeHTTP(response, probe)
			}
			if !admitted {
				requireDelegationRefusal(t, "chain "+name, response)
				if ran != 0 || delegationKeyCount(t, rig.database, key) != beforeKeys {
					t.Fatalf("forbidden route ran %d handlers or claimed a key", ran)
				}
				if route.Version == apiV2 {
					refusedV2++
				}
				mounted := rig.serve(delegationInventoryProbe(t, caller, route, scene, token, key))
				requireDelegationRefusal(t, "mounted "+name, mounted)
				if delegationKeyCount(t, rig.database, key) != beforeKeys {
					t.Fatal("mounted forbidden route claimed a key")
				}
			} else {
				wantScope := delegationInventoryNeedsScope(route)
				if wantScope {
					if response.Code != http.StatusForbidden || gateRefusalOf(response).Code != readWalkScopeCode || ran != 0 {
						t.Fatalf("session read's ordinary authority = %d %s, ran=%d; want scope refusal", response.Code, response.Body.String(), ran)
					}
				} else if response.Code != http.StatusNoContent || ran != 1 {
					t.Fatalf("admitted chain = %d %s, ran=%d; want its sentinel once", response.Code, response.Body.String(), ran)
				}
			}
		})
		walked++
	}
	if mounted := len(rig.served.routeIndex) + len(rig.served.routeIndexV2); walked == 0 || walked != mounted ||
		operations != 12 || computations != 6 || reads == 0 || writingGETs == 0 || refusedV2 == 0 {
		t.Fatalf("inventory walked=%d mounted=%d operations=%d computations=%d reads=%d writing GETs=%d forbidden v2=%d", walked, mounted, operations, computations, reads, writingGETs, refusedV2)
	}

	opened := 0
	live := httptest.NewRecorder()
	rig.served.liveSocketHandler(func(http.ResponseWriter, *http.Request) { opened++ }).ServeHTTP(live,
		caller.presenting(t, http.MethodGet, liveSocketPattern, token, nil))
	requireDelegationRefusal(t, "live socket chain", live)
	if opened != 0 {
		t.Fatal("delegated token opened a live socket")
	}
	requireDelegationRefusal(t, "mounted live socket", rig.serve(caller.presenting(t, http.MethodGet, liveSocketPattern, token, nil)))
	requireDelegationStatus(t, "document socket", rig.serve(caller.presenting(t, http.MethodGet, "/ws/doc/"+scene.document, token, nil)), http.StatusUnauthorized)
	t.Logf("walked %d mounted v1/v2 rows, %d reads, all %d body computations, all %d answer operations, %d state-writing GETs and both sockets", walked, reads, computations, operations, writingGETs)
}
