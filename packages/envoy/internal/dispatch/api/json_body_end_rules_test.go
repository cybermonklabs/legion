package api

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestAMemberRuleHoldsForEveryBodyThatIsRead(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "CORE", "One JSON value")
	ask := openAskAs(t, handler, issue, agentSession, "Which one?")
	values := map[string]any{"default_assignee": "alice", "default_repository": "acme/widgets", "proven_sessions": true, "asked_of": "alice"}
	snapshot := func() string {
		t.Helper()
		var state string
		if err := database.Pool.QueryRow(t.Context(), `
			select jsonb_build_object(
				'projects', (select jsonb_agg(to_jsonb(p) order by p.key) from projects p),
				'asks', (select jsonb_agg(to_jsonb(a) order by a.id) from asks a),
				'events', (select count(*) from events),
				'keys', (select count(*) from request_keys)
			)::text
		`).Scan(&state); err != nil {
			t.Fatalf("read the stored state: %v", err)
		}
		return state
	}
	ruled, heldByTheRoute := 0, 0
	for _, route := range readOnlyTable() {
		if route.Version != apiV2 {
			continue
		}
		for _, rule := range route.Authorities {
			if rule.Where.In != partBody {
				continue
			}
			held := callerRuleScopes(route.Caller)
			if !slices.ContainsFunc(rule.Scopes, func(scope string) bool { return !slices.Contains(held, scope) }) {
				heldByTheRoute++
				continue
			}
			ruled++
			token := personalTokenHolding(t, database, held...)
			members := map[string]any{}
			if arm, union := route.Body.Arms[rule.Value]; union {
				encoded, err := json.Marshal(arm)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(encoded, &members); err != nil {
					t.Fatal(err)
				}
				members[rule.Where.Name] = rule.Value
			} else if value, given := values[rule.Where.Name]; given {
				members[rule.Where.Name] = value
			} else {
				t.Fatalf("%s %s: give the member %s a value here", route.Method, route.Pattern, rule.Where.Name)
			}
			encoded, err := json.Marshal(members)
			if err != nil {
				t.Fatal(err)
			}
			path := strings.NewReplacer("/projects/{key}", "/projects/CORE", "/asks/{id}", "/asks/"+ask, "{id}", "00000000-0000-0000-0000-000000000001").Replace(route.Pattern)
			what := fmt.Sprintf("%s %s, %s", route.Method, route.Pattern, rule)
			before := snapshot()
			send := func(body string) *httptest.ResponseRecorder {
				request := rawJSONRequest(route.Method, path, body)
				request.Header.Set("Authorization", "Bearer "+token)
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				return response
			}
			if response := send(string(encoded)); response.Code != http.StatusForbidden || gateRefusalOf(response).Code != "OAUTH_SCOPE_REQUIRED" {
				t.Errorf("%s, the body alone = %d %s; want 403 OAUTH_SCOPE_REQUIRED", what, response.Code, response.Body.String())
			}
			for _, tail := range jsonBodyTails() {
				if response := send(string(encoded) + tail.text); response.Code != http.StatusBadRequest || gateRefusalOf(response).Code != "INVALID_JSON" {
					t.Errorf("%s, a %s after the body = %d %s; want 400 INVALID_JSON", what, tail.name, response.Code, response.Body.String())
				}
			}
			if after := snapshot(); after != before {
				t.Errorf("%s stored a change:\nbefore=%s\nafter=%s", what, before, after)
			}
		}
	}
	if ruled == 0 {
		t.Fatal("the route table holds no rule on a member of a body")
	}
	t.Logf("%d rules, beside %d that ask for no more than their route does", ruled, heldByTheRoute)
}

func TestADelegatedBodyIsOneJSONValue(t *testing.T) {
	t.Parallel()
	rig := newDelegationAPIRig(t)
	own := seedProject(t, rig.brokerTokenRig, "ACME", "One JSON value")
	operations := delegationOperations("/api/v2", rig.scene(t, own))
	operationOf := func(route apiRoute) (delegationOperation, bool) {
		mux := http.NewServeMux()
		mux.HandleFunc(route.Method+" "+route.Pattern, func(http.ResponseWriter, *http.Request) {})
		for _, operation := range operations {
			if _, pattern := mux.Handler(httptest.NewRequest(operation.method, operation.path, nil)); pattern != "" {
				return operation, true
			}
		}
		return delegationOperation{}, false
	}
	sent := 0
	send := func(t *testing.T, operation delegationOperation, body string, length int64) *httptest.ResponseRecorder {
		t.Helper()
		request := rig.caller.presenting(t, operation.method, operation.path, rig.token, nil)
		request.Header.Set("Content-Type", "application/json")
		sent++
		request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("json-body-end-%d", sent))
		request.Body, request.ContentLength = io.NopCloser(strings.NewReader(body)), length
		return rig.serve(request)
	}
	walked := 0
	for _, route := range readOnlyTable() {
		if route.Version != apiV2 || route.Delegation == "" {
			continue
		}
		walked++
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			operation, found := operationOf(route)
			if !found {
				t.Fatal("no operation of the fixture reaches this route")
			}
			members := maps.Clone(operation.body)
			if members == nil {
				members = map[string]any{}
			}
			members["unlisted"] = true
			encoded, err := json.Marshal(members)
			if err != nil {
				t.Fatal(err)
			}
			whole := string(encoded)
			before := delegationEffectSnapshot(t, rig)
			requireDelegationRefusal(t, "the body alone", send(t, operation, whole, int64(len(whole))))
			for _, tail := range append(jsonBodyTails(), jsonBodyTail{name: "no value"}) {
				body := whole + tail.text
				if tail.text == "" {
					body = ""
				}
				for _, length := range []int64{int64(len(body)), -1} {
					response := send(t, operation, body, length)
					if refusal := gateRefusalOf(response); response.Code != http.StatusBadRequest || refusal.Code != "INVALID_JSON" {
						t.Errorf("%s, content length %d = %d %s; want 400 INVALID_JSON", tail.name, length, response.Code, response.Body.String())
					}
				}
			}
			delegationUnchanged(t, rig, before, "a body that is not one JSON value")
		})
	}
	if walked == 0 {
		t.Fatal("the route table holds no route to walk")
	}
}

func TestADelegatedRequestWithNoBodyIsRefusedWhereItsStateIsAskedFor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, state string
		delegated   bool
		want        string
	}{
		{"a delegated caller of an operation with a state", "resolved", true, delegationOnlyCode},
		{"a delegated caller of an operation without one", "", true, ""},
		{"another caller", "resolved", false, ""},
	} {
		for _, length := range []int64{0, -1} {
			decoder := &v2Decoder{v2DecoderKey: v2DecoderKey{
				optional: true, bodyType: reflect.TypeFor[struct{}](), delegation: delegationResolve, delegationState: row.state,
			}}
			request := rawJSONRequest(http.MethodPost, "/walked", "")
			request.ContentLength = length
			err := decoder.readJSON(request, &v2Request{delegated: row.delegated})
			if got := refusalCodeOf(err); got != row.want {
				t.Errorf("%s, content length %d: refusal %q (%v), want %q", row.name, length, got, err, row.want)
			}
		}
	}
}

func TestADelegatedListBodyIsNoStateRequest(t *testing.T) {
	t.Parallel()
	walked := 0
	for _, route := range readOnlyTable() {
		if route.Version != apiV2 || route.DelegationState == "" {
			continue
		}
		walked++
		for _, row := range []struct {
			name, body string
			delegated  bool
			want       string
		}{
			{"a delegated caller's list", `[]`, true, "INVALID_JSON"},
			{"a delegated caller's permitted state", `{"state":"` + route.DelegationState + `"}`, true, ""},
			{"another caller's list", `[]`, false, "STATE_INVALID"},
		} {
			request := rawJSONRequest(route.Method, "/walked", row.body)
			if row.delegated {
				request = markedDelegated(request)
			}
			_, err := mustV2Decoder(route).readBody(request)
			if got := refusalCodeOf(err); got != row.want {
				t.Errorf("%s %s, %s: %q (%v), want %q", route.Method, route.Pattern, row.name, got, err, row.want)
			}
		}
	}
	if walked == 0 {
		t.Fatal("no /api/v2 route has a delegated state")
	}
}
