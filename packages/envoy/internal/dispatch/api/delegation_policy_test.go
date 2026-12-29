package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	"POST /api/v1/projects/{key}/delivery-rank":    true,
	"POST /api/v2/projects/{key}/delivery-rank":    true,
	"POST /api/v1/issues/{key}/results/dry-run":    true,
	"POST /api/v2/issues/{key}/results/dry-run":    true,
	"POST /api/v1/delivery-rank":                   true,
	"POST /api/v2/delivery-rank":                   true,
}

func delegationInventoryRead(route apiRoute) bool {
	read := declaredClass(route)
	return route.Method == http.MethodGet && read.Writes == readWritesNothing
}

func delegationInventoryNeedsScope(route apiRoute) bool {
	if len(callerRuleScopes(route.Caller)) != 0 {
		return true
	}
	for _, rule := range route.Authorities {
		if holdsFor(rule, &v2Request{}) && len(rule.Scopes) != 0 {
			return true
		}
	}
	return false
}

func delegationInventoryProbe(t *testing.T, caller *brokerCaller, route apiRoute, scene delegationScene, token, key string) *http.Request {
	t.Helper()
	path := readOnlyProbePath(route.Pattern)
	body := routeProbePayload(route)
	name := route.Method + " " + route.Pattern
	if name == outsideTaskGrantsReadRow {
		path = strings.Replace(path, "/projects/TEST", "/projects/"+scene.key, 1)
	}
	if delegationOperationRows[name] || delegationComputationRows[name] {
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
		case route.Pattern == "/api/v1/delivery-rank", route.Pattern == "/api/v2/delivery-rank":
			body = json.RawMessage(`{"issues":[]}`)
		case strings.HasSuffix(route.Pattern, "/delivery-rank"):
			body = json.RawMessage(`{"returned":[],"starting":[]}`)
		case strings.HasSuffix(route.Pattern, "/results/dry-run"):
			body = json.RawMessage(`{"check":"k1","commit":"` + headCommit + `","verdict":"pass"}`)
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

	for index, route := range readOnlyTable() {
		name := route.Method + " " + route.Pattern
		t.Run(name, func(t *testing.T) {
			outsideRoster := name == outsideTaskGrantsReadRow
			admitted := route.CallerIntrospection || delegationInventoryRead(route) || delegationComputationRows[name] || delegationOperationRows[name]
			var callerRefusal apicode.Code
			key := fmt.Sprintf("delegation-inventory-%d", index)
			beforeKeys := delegationKeyCount(t, rig.database, key)
			ran := 0
			probeRoute := route
			probeRoute.Handler = func(w http.ResponseWriter, _ *http.Request) {
				ran++
				w.WriteHeader(http.StatusNoContent)
			}
			switch route.Caller.Kind {
			case callerBrowser, callerBrowserSignIn:
				if admitted {
					callerRefusal = callerRuleRefusalCode(route.Caller)
				}
			case callerProjectRepositoryReader, callerServiceAlone, callerUnscoped, callerExclusionRosterReader,
				callerAccessAccount, callerSessionMoveConsumer, callerBoxSession, callerProvenSession, callerPrivacyStore, callerReportSession, callerWorkflowWaitSession,
				callerReportDaemon, callerNamedSession:
				if admitted && !outsideRoster {
					probeRoute.Caller = callerRule{Kind: callerSignedIn}
				}
			case callerAdmin:
				probeRoute.Caller = callerRule{Kind: callerPerson}
			case callerAdminApprove:
				probeRoute.Caller = callerRule{Kind: callerPersonApprove}
			}
			if outsideRoster {
				callerRefusal = apicode.RunReportForbidden
			}
			response := httptest.NewRecorder()
			probe := delegationInventoryProbe(t, caller, route, scene, token, key)
			if delegationOperationRows[name] || delegationComputationRows[name] || outsideRoster {
				mux := http.NewServeMux()
				mux.Handle(name, rig.served.routeHandler(probeRoute))
				mux.ServeHTTP(response, probe)
			} else {
				rig.served.routeHandler(probeRoute).ServeHTTP(response, probe)
			}
			if !admitted || !callerRefusal.IsZero() {
				if ran != 0 {
					t.Fatalf("refused chain ran its handler %d times; want none", ran)
				}
				requireRefusal := func(what string, response *httptest.ResponseRecorder) {
					t.Helper()
					if callerRefusal.IsZero() {
						requireDelegationRefusal(t, what, response)
						return
					}
					code := callerRefusal.Name()
					if why := notTheGatesRefusal(response, code, ""); why != "" {
						t.Fatalf("%s %s, want its caller rule's 403 %s", what, why, code)
					}
				}
				requireRefusal("chain "+name, response)
				if delegationKeyCount(t, rig.database, key) != beforeKeys {
					t.Fatal("forbidden chain claimed a key")
				}
				mounted := rig.serve(delegationInventoryProbe(t, caller, route, scene, token, key))
				requireRefusal("mounted "+name, mounted)
				if delegationKeyCount(t, rig.database, key) != beforeKeys {
					t.Fatal("mounted forbidden route claimed a key")
				}
				if outsideRoster {
					const daemon = "outside-task-grants-daemon"
					rig.broker.Says(daemon, liveDaemonTokenOf(caller.jkt, scene.key))
					own := rig.serve(delegationInventoryProbe(t, caller, route, scene, daemon, key))
					requireDelegationStatus(t, "mounted roster for its proven daemon", own, http.StatusOK)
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
	requireDelegationRefusal(t, "mounted document socket", rig.serve(caller.presenting(t, http.MethodGet, "/ws/doc/"+scene.document, token, nil)))
}

func TestDelegationPolicyHoldsRowReadsToComputations(t *testing.T) {
	t.Parallel()
	marked := func(row routeRow) []apiRoute {
		mounted := mountRow(row)
		for at := range mounted {
			mounted[at].DelegationRead = true
		}
		return mounted
	}
	rank := routeRow{Method: http.MethodPost, Pattern: "/widget-ranks", Caller: callerRule{Kind: callerSignedIn}, Resource: "widget-ranks", Kind: kindComputation}
	t.Run("a computation at both versions", func(t *testing.T) {
		table := marked(rank)
		if faults := applyDelegationPolicy(table, nil); len(faults) != 0 {
			t.Fatalf("faults = %q; want none", faults)
		}
		for _, route := range table {
			if !admitsDelegation(route.policy(), route.Method) {
				t.Fatalf("%s %s is refused to a delegated token; want it admitted", route.Method, route.Pattern)
			}
		}
	})

	collection := rank
	collection.Pattern, collection.Resource, collection.Kind, collection.Versions = "/widgets", "widgets", kindCollection, onlyV2
	state := rank
	state.Method, state.Pattern, state.Kind, state.Versions = http.MethodPut, "/widgets/{id}/state", kindState, onlyV2
	successorOfAFile := rank
	successorOfAFile.Versions = onlyV2
	routeFile := apiRoute{
		routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v1/widgets/rank", Caller: callerRule{Kind: callerSignedIn}},
		Version:  apiV1, Successor: successorIs(http.MethodPost, "/widget-ranks"),
	}
	for _, refused := range []struct {
		name, route string
		table       []apiRoute
	}{
		{"a POST collection", "POST /api/v2/widgets", marked(collection)},
		{"a PUT state", "PUT /api/v2/widgets/{id}/state", marked(state)},
		{"a computation a route file answers for", "POST /api/v2/widget-ranks", append(marked(successorOfAFile), routeFile)},
	} {
		t.Run(refused.name, func(t *testing.T) {
			faults := applyDelegationPolicy(refused.table, nil)
			if len(faults) != 1 || !strings.HasPrefix(faults[0], refused.route+" ") {
				t.Fatalf("faults = %q; want one naming %s", faults, refused.route)
			}
		})
	}
}

func TestADelegatedWriteWithTwoForbiddenMembersIsRefusedForTheFirstByName(t *testing.T) {
	t.Parallel()
	data := []byte(`{"target":"role:planner","mentions":[],"body":"A note."}`)
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		err := delegationBodyRefusal(apiRoute{Delegation: delegationIssueComment}, members, data)
		if err == nil || !strings.Contains(err.Error(), `member "mentions" `) {
			t.Fatalf("the refusal of a delegated comment that sends mentions and target = %v, want it to name mentions", err)
		}
	}
}
