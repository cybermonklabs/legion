package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func TestOwnRefusalMarksOnlyProblemFormAndBrokerRoutes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		form   RefusalForm
		broker bool
		marked bool
	}{
		{"plain-v2", RefusalPlain, false, false},
		{"problem-v2", RefusalProblem, false, true},
		{"plain-broker-v2", RefusalPlain, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
			pattern := "/api/v2/marker-" + row.name
			route := v1Route(served, keyedRigRoute(pattern))
			route.Version, route.RefusalForm = apiV2, row.form
			if row.broker {
				route.Refusals = []apicode.Refusal{brokerUnconfiguredRefusal}
			}
			routes := []apiRoute{route}
			served.brokerRoutes = served.mountBrokerReplays(routes)
			route = routes[0]
			mux := http.NewServeMux()
			mux.HandleFunc(http.MethodPost+" "+pattern, routeContext(withMount(&mount{version: apiV2, route: &route},
				served.gateCallerScopes(route, served.keyedWrites(route, func(w http.ResponseWriter, r *http.Request) {
					writeError(w, r, apicode.InvalidBody, "the marker probe refuses this body")
				})))))
			first := keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{}, "alice", row.name)
			if first.Code != http.StatusBadRequest {
				t.Fatalf("first answer = %d %s, want 400", first.Code, first.Body)
			}
			var marked bool
			if err := database.Pool.QueryRow(t.Context(), `select headers::jsonb ? $3 from request_keys where login = $1 and idempotency_key = $2`,
				"alice", row.name, storedOwnRefusal).Scan(&marked); err != nil {
				t.Fatal(err)
			}
			if marked != row.marked {
				t.Errorf("stored own-refusal marker = %t, want %t", marked, row.marked)
			}
			repeat := keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{}, "alice", row.name)
			if repeat.Code != first.Code || repeat.Body.String() != first.Body.String() || repeat.Header().Get("Content-Type") != first.Header().Get("Content-Type") || !replayed(repeat) {
				t.Fatalf("repeat = %d %s, want the first answer %d %s", repeat.Code, repeat.Body, first.Code, first.Body)
			}
			if _, disclosed := repeat.Header()[storedOwnRefusal]; disclosed {
				t.Error("the private marker reached the replay's response headers")
			}
			if row.form == RefusalPlain && !row.broker {
				route.RefusalForm = RefusalProblem
				converted := keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{}, "alice", row.name)
				if converted.Code != first.Code || converted.Header().Get("Content-Type") != apirefusal.ProblemContentType {
					t.Fatalf("a later problem-form route replayed %d %s %s, want the earlier refusal converted to a problem", converted.Code, converted.Header().Get("Content-Type"), converted.Body)
				}
			}
		})
	}
}

func TestV1BrokerReplayFollowsItsMountedV2Successor(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	legacy := v1Route(served, keyedRigRoute("/api/v1/new-broker-entry"))
	legacy.Successor = successorIs(http.MethodPost, "/new-broker-entry")
	modern := apiRoute{
		routeRow: routeRow{
			Method: http.MethodPost, Pattern: "/api/v2/new-broker-entry",
			Caller: callerRule{Kind: callerSignedIn}, Refusals: []apicode.Refusal{brokerUnconfiguredRefusal},
		},
		Version: apiV2,
	}
	unrelated := v1Route(served, keyedRigRoute("/api/v1/unrelated-replay"))
	unrelated.Successor = successorIs(http.MethodGet, "/new-broker-entry")
	routes := []apiRoute{legacy, modern, unrelated}
	served.brokerRoutes = served.mountBrokerReplays(routes)
	legacy, modern, unrelated = routes[0], routes[1], routes[2]
	for _, route := range []apiRoute{legacy, modern} {
		if !served.brokerRoutes[route.Method+" "+route.Pattern] || route.Replay == nil {
			t.Fatalf("%s %s has no broker replay derived from its v2 declaration", route.Method, route.Pattern)
		}
	}
	if served.brokerRoutes[unrelated.Method+" "+unrelated.Pattern] || unrelated.Replay != nil {
		t.Fatal("a successor with another method acquired the broker replay")
	}
	runs := 0
	mux := http.NewServeMux()
	mux.HandleFunc(http.MethodPost+" "+legacy.Pattern, routeContext(withMount(&mount{version: apiV1, route: &legacy},
		served.gateCallerScopes(legacy, served.keyedWrites(legacy, func(w http.ResponseWriter, r *http.Request) {
			runs++
			writeError(w, r, apicode.InvalidBody, "the route refuses this body")
		})))))
	const key = "new-broker-entry"
	first := keyedRequest(t, mux, http.MethodPost, legacy.Pattern, nil, "alice", key)
	if first.Code != http.StatusBadRequest {
		t.Fatalf("first answer = %d %s, want 400", first.Code, first.Body)
	}
	var marked bool
	if err := database.Pool.QueryRow(t.Context(),
		`select headers::jsonb ? $3 from request_keys where login = $1 and idempotency_key = $2`,
		"alice", key, storedOwnRefusal).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if !marked {
		t.Error("a v1 broker route's own refusal has no provenance marker")
	}
	canary := plantedCanary()
	seedExec(t, database, "an older broker answer on a new v1 route", `
		update request_keys set status = $3, response = $4, headers = $5::jsonb
		where login = $1 and idempotency_key = $2`, "alice", key, http.StatusConflict,
		[]byte(`{"code":"GRANT_MOVING","error":"`+canary+`","answer_id":"answer-new-route"}`),
		`{"Content-Type":["application/json"]}`)
	repeat := keyedRequest(t, mux, http.MethodPost, legacy.Pattern, nil, "alice", key)
	body := decodeBody[brokerRefusalV2](t, repeat)
	if repeat.Code != http.StatusConflict || !replayed(repeat) || body.Code != "GRANT_MOVING" ||
		body.Error != "the grant moved to another box each time the revoke read it, so nothing was revoked: run the same revoke again" ||
		body.AnswerID != "answer-new-route" || strings.Contains(repeat.Body.String(), canary) || runs != 1 {
		t.Fatalf("replay = %d %s, replayed %v, handler runs %d, want the broker's fixed refusal without another run",
			repeat.Code, repeat.Body, replayed(repeat), runs)
	}
}
