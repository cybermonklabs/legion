package api

// kept_replay_r2_test.go drives the replay of an answer an earlier build kept under an
// idempotency key (replayStoredAnswer, decision D15 of dispatch://INFRA-7638): a kept 2xx is
// replayed byte for byte, a kept refusal the secrets broker wrote on a route that relays it under
// decision D1's rule on /api/v1 and /api/v2's fixed broker messages on /api/v2, a kept refusal of
// any other route, or one the broker route wrote itself, with the fixed message of its code where
// the code is one whose live message named what a system Dispatch calls answered, and every other
// refusal byte for byte. A key lives a day, so a
// body an earlier build stored with GitHub's, the listener's or the broker's words in it is
// replayed by this build, and R2 holds the replay as it holds a live answer.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// keptReplayRig is one route behind the keyed layer, mounted under the version a replay reads
// (withMount) and the BrokerRelay fact the route table states for it, with a database a kept
// answer is seeded in.
type keptReplayRig struct {
	handler  http.Handler
	database *store.Store
	method   string
	pattern  string
	target   string
}

// newKeptReplayRig mounts method and pattern at version under the keyed layer, as register mounts
// a keyed route, with a handler that fails the test: every request of this test is answered by the
// key its first request left, and none of them runs the handler.
func newKeptReplayRig(t *testing.T, version apiVersion, method, pattern, target string) *keptReplayRig {
	t.Helper()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	route := v1Route(served, routeDecl{Method: method, Pattern: pattern, BrokerRelay: relaysTheBroker(served, method, pattern)}, nil)
	mux := http.NewServeMux()
	name := method + " " + pattern
	mux.HandleFunc(name, routeContext(withMount(&mount{version: version, name: name}, nil,
		served.keyedWrites(route, func(http.ResponseWriter, *http.Request) {
			t.Errorf("%s ran its handler: the repeat was not answered from its key", name)
		}))))
	return &keptReplayRig{handler: mux, database: database, method: method, pattern: pattern, target: target}
}

// relaysTheBroker reports whether the route table of served mounts method and pattern as a route
// that relays the secrets broker (routeDecl.BrokerRelay).
func relaysTheBroker(served *server, method, pattern string) bool {
	return slices.ContainsFunc(served.routes(), func(route apiRoute) bool {
		return route.Method == method && route.Pattern == pattern && route.BrokerRelay
	})
}

// keep writes the row of a key whose first request answered status with body, as an earlier build
// of Dispatch left it, and answers the repeat of that key.
func (rig *keptReplayRig) keep(t *testing.T, key string, status int, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := jsonRequest(t, rig.method, rig.target, keptReplayBody, keptReplayPathValues(rig.pattern, rig.target))
	holdRequestKey(t, rig.database, heldKey{login: "alice", key: key, status: &status, request: request, pattern: rig.pattern})
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update request_keys set response = $3, headers = $4
		where login = $1 and idempotency_key = $2
	`, "alice", key, []byte(body), []byte(`{"Content-Type":["application/json"]}`)); err != nil {
		t.Fatalf("store the kept answer of %s: %v", key, err)
	}
	return keyedRequest(t, rig.handler, rig.method, rig.target, keptReplayBody, "alice", key)
}

// keptReplayBody is the body of every request of this test: the digest of the first request and of
// its repeat must match, and what is in it does not matter, since no handler runs.
var keptReplayBody = map[string]any{"state": "approved"}

// keptReplayPathValues is the path values the mux sets for target under pattern, which the
// request's digest holds (writeRequestFields).
func keptReplayPathValues(pattern, target string) map[string]string {
	wildcards := strings.Split(strings.Trim(pattern, "/"), "/")
	segments := strings.Split(strings.Trim(target, "/"), "/")
	values := make(map[string]string)
	for i, segment := range wildcards {
		if i >= len(segments) || len(segment) < 3 || segment[0] != '{' || segment[len(segment)-1] != '}' {
			continue
		}
		values[segment[1:len(segment)-1]] = segments[i]
	}
	return values
}

// r2KeptRefusal is the code and the message a replayed refusal carries, and the members its body
// holds beside them.
func r2KeptRefusal(t *testing.T, response *httptest.ResponseRecorder) (code, message string, members []string) {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("the replayed refusal %q is no JSON object: %v", response.Body, err)
	}
	for name := range body {
		if name != "code" && name != "error" {
			members = append(members, name)
		}
	}
	code, _ = body["code"].(string)
	message, _ = body["error"].(string)
	if !replayed(response) {
		t.Errorf("the replay carries no %s: ?1", contracts.IdempotencyReplayedHeader)
	}
	if got := response.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("the replay's Content-Type = %q, want application/json", got)
	}
	return code, message, members
}

func TestAKeptRefusalIsReplayedWithoutUpstreamText(t *testing.T) {
	t.Parallel()
	const canary = r2Canary
	const brokerV1 = "/api/v1/credential-requests/{id}/approve"
	const brokerV2 = "/api/v2/credential-requests/{id}/state"
	const resultsRoute = "/api/v1/projects/{key}/results"

	t.Run("a kept 2xx is replayed byte for byte", func(t *testing.T) {
		t.Parallel()
		rig := newKeptReplayRig(t, apiV1, http.MethodPost, brokerV1, "/api/v1/credential-requests/rec1/approve")
		const stored = `{"id":"rec1","state":"approved","note":"` + canary + `"}`
		response := rig.keep(t, "kept-2xx", http.StatusOK, stored)
		if response.Code != http.StatusOK || response.Body.String() != stored {
			t.Fatalf("a kept 2xx replayed %d %q, want 200 %q", response.Code, response.Body, stored)
		}
		if !replayed(response) {
			t.Error("the kept 2xx carries no Idempotency-Replayed")
		}
	})

	t.Run("a broker relay on /api/v1", func(t *testing.T) {
		t.Parallel()
		declared := r2Fixture(t, "broker-refusals", "decide-on-broker-page.http").withJSON(t, func(body map[string]any) {
			body["error"] = body["error"].(string) + ": " + r2UpstreamText
			body["detail"] = canary
		})
		for _, row := range []struct {
			name, key, stored string
			status            int
			code, message     string
			members           []string
		}{
			{
				name: "a declared code", key: "v1-declared", stored: string(declared.body), status: http.StatusForbidden,
				code: "DECIDE_ON_BROKER_PAGE", message: brokerFixedMessages[brokerDecideOnBrokerPageRefusal.Code],
				members: []string{"answer_id", "approve_url"},
			},
			{
				name: "an undeclared code", key: "v1-undeclared", status: http.StatusConflict,
				stored: `{"code":"GRANT_SHIFTING","error":"the grant moved: ` + canary + `"}`,
				code:   "GRANT_SHIFTING", message: "the secrets broker answered 409 GRANT_SHIFTING",
			},
			{
				name: "a 3xx the broker answered", key: "v1-redirect", status: http.StatusMultipleChoices,
				stored: `{"code":"GRANT_SHIFTING","error":"the grant moved: ` + canary + `"}`,
				code:   "GRANT_SHIFTING", message: "the secrets broker answered 300 GRANT_SHIFTING",
			},
			{
				name: "a gateway's page", key: "v1-gateway", status: http.StatusBadGateway,
				stored: "<html>Bad Gateway: " + canary + "</html>",
				code:   "AGENT_SECRETS_UNAVAILABLE", message: brokerUnreadableMessage,
			},
			{
				name: "a refusal Dispatch wrote itself", key: "v1-feature-off", status: http.StatusNotFound,
				stored: `{"code":"FEATURE_OFF","error":"agent-secrets is not configured on this Dispatch"}`,
				code:   "FEATURE_OFF", message: "agent-secrets is not configured on this Dispatch",
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				rig := newKeptReplayRig(t, apiV1, http.MethodPost, brokerV1, "/api/v1/credential-requests/rec1/approve")
				response := rig.keep(t, row.key, row.status, row.stored)
				code, message, members := r2KeptRefusal(t, response)
				if response.Code != row.status || code != row.code || message != row.message {
					t.Fatalf("the replay = %d %s, want %d %s %q", response.Code, response.Body, row.status, row.code, row.message)
				}
				if strings.Contains(response.Body.String(), canary) || strings.Contains(response.Body.String(), "upstream-only diagnostic") {
					t.Errorf("the replay holds the broker's words: %s", response.Body)
				}
				if len(members) != len(row.members) {
					t.Errorf("the replay holds the members %q, want %q", members, row.members)
				}
			})
		}
	})

	t.Run("a broker relay on /api/v2", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, key, stored string
			status            int
			code, message     string
		}{
			{
				name: "a declared code", key: "v2-declared", status: http.StatusForbidden,
				stored: `{"code":"DECIDE_ON_BROKER_PAGE","error":"decide on the broker's page: ` + canary + `","answer_id":"a1"}`,
				code:   "DECIDE_ON_BROKER_PAGE", message: brokerFixedMessages[brokerDecideOnBrokerPageRefusal.Code],
			},
			{
				name: "an undeclared code", key: "v2-undeclared", status: http.StatusBadGateway,
				stored: `{"code":"AGENT_SECRETS_REFUSAL_UNDECLARED","error":"the secrets broker answered 409 GRANT_SHIFTING: ` + canary + `"}`,
				code:   "AGENT_SECRETS_REFUSAL_UNDECLARED", message: "the secrets broker answered 409 GRANT_SHIFTING",
			},
			{
				name: "a refusal Dispatch wrote itself", key: "v2-feature-off", status: http.StatusNotFound,
				stored: `{"code":"FEATURE_OFF","error":"agent-secrets is not configured on this Dispatch"}`,
				code:   "FEATURE_OFF", message: "agent-secrets is not configured on this Dispatch",
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				rig := newKeptReplayRig(t, apiV2, http.MethodPut, brokerV2, "/api/v2/credential-requests/rec1/state")
				response := rig.keep(t, row.key, row.status, row.stored)
				code, message, _ := r2KeptRefusal(t, response)
				if response.Code != row.status || code != row.code || message != row.message {
					t.Fatalf("the replay = %d %s, want %d %s %q", response.Code, response.Body, row.status, row.code, row.message)
				}
				if strings.Contains(response.Body.String(), canary) {
					t.Errorf("the replay holds the broker's words: %s", response.Body)
				}
			})
		}
	})

	t.Run("an upstream code on a route that is no broker relay", func(t *testing.T) {
		t.Parallel()
		rig := newKeptReplayRig(t, apiV1, http.MethodPost, resultsRoute, "/api/v1/projects/CORE/results")
		stored := `{"code":"CHECK_RUN_NOT_SHOWN","error":"GitHub refuses Dispatch the read of check run 61: ` + canary + `"}`
		response := rig.keep(t, "results-check-run", http.StatusForbidden, stored)
		code, message, members := r2KeptRefusal(t, response)
		if response.Code != http.StatusForbidden || code != "CHECK_RUN_NOT_SHOWN" {
			t.Fatalf("the replay = %d %s, want 403 CHECK_RUN_NOT_SHOWN", response.Code, response.Body)
		}
		if message != upstreamRefusalMessages[apicode.CheckRunNotShown] || strings.Contains(response.Body.String(), canary) {
			t.Fatalf("the replay's message = %q, want the fixed message and none of GitHub's words", message)
		}
		if len(members) != 0 {
			t.Errorf("the replay holds the members %q, want code and error alone", members)
		}
	})

	t.Run("a local refusal is replayed byte for byte", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, key, stored string
			status            int
		}{
			{
				name: "a precondition", key: "local-precondition", status: http.StatusConflict,
				stored: `{"code":"PRECONDITION_FAILED","error":"the document moved on since the read","document":"sha256:0"}`,
			},
			{
				name: "an external link another issue holds", key: "local-link", status: http.StatusConflict,
				stored: `{"code":"EXTERNAL_LINK_TAKEN","error":"https://github.com/acme/widgets/pull/9 is already linked from another issue"}`,
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				rig := newKeptReplayRig(t, apiV1, http.MethodPost, resultsRoute, "/api/v1/projects/CORE/results")
				response := rig.keep(t, row.key, row.status, row.stored)
				if response.Code != row.status || response.Body.String() != row.stored {
					t.Fatalf("the replay = %d %q, want %d %q", response.Code, response.Body, row.status, row.stored)
				}
				if !replayed(response) {
					t.Error("the replay carries no Idempotency-Replayed")
				}
			})
		}
	})
}
