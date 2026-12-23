package api

// kept_refusal_replay_test.go drives the replay of a refusal kept under an idempotency key
// (replayStoredAnswer). A non-2xx answer this build kept, whatever wrote it, is kept with the mark
// that this build kept it and replayed byte for byte. A row with no mark was kept by an earlier
// build: a kept 2xx is replayed byte for byte, a kept refusal the secrets broker wrote on a route
// that relays it under relayBrokerResponse's rule on /api/v1 and /api/v2's fixed broker messages
// on /api/v2, a kept refusal of any other route, or one the broker route wrote itself, with the
// fixed message of its code where the code is one whose live message named what a system Dispatch
// calls answered and the message is not one that build wrote itself, and every other refusal byte
// for byte. A key lives a day, so a body an earlier build stored with GitHub's, the listener's or
// the broker's words in it is replayed by this build, and is held as a live answer is.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// keptReplayRig is one route behind the keyed layer, mounted under the version a replay reads
// (withMount) with the route the server's table mounts at that method and pattern, whose form its
// refusals take (apiRoute.refusalForm), and the BrokerRelay the route table derives for it,
// with a database a kept answer is seeded in. answers is the handler's answer of the request sent
// under each key (answerTwice); a request under any other key must be answered by its key.
type keptReplayRig struct {
	handler  http.Handler
	database *store.Store
	method   string
	pattern  string
	target   string
	answers  map[string]http.HandlerFunc
}

// newKeptReplayRig mounts method and pattern at version under the keyed layer, as register mounts
// a keyed route, with a handler that answers the request of a key answerTwice names and fails the
// test for any other: a row keep seeds is answered by its key, and runs no handler.
func newKeptReplayRig(t *testing.T, version apiVersion, method, pattern, target string) *keptReplayRig {
	t.Helper()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	row, found := servedRouteOf(served, method, pattern)
	route := v1Route(served, routeDecl{Method: method, Pattern: pattern}, nil)
	route.BrokerRelay = found && row.BrokerRelay
	mux := http.NewServeMux()
	name := method + " " + pattern
	mounted := &mount{version: version, name: name}
	if found {
		mounted.route = &row
	}
	rig := &keptReplayRig{database: database, method: method, pattern: pattern, target: target, answers: map[string]http.HandlerFunc{}}
	mux.HandleFunc(name, routeContext(withMount(mounted, nil,
		served.keyedWrites(route, func(w http.ResponseWriter, r *http.Request) {
			answer, named := rig.answers[r.Header.Get(contracts.IdempotencyKeyHeader)]
			if !named {
				t.Errorf("%s ran its handler: the repeat was not answered from its key", name)
				return
			}
			answer(w, r)
		}))))
	rig.handler = mux
	return rig
}

// answerTwice sends the request under key twice: answer answers the first, as this build's
// handler, and the key the second.
func (rig *keptReplayRig) answerTwice(t *testing.T, key string, answer http.HandlerFunc) (first, repeat *httptest.ResponseRecorder) {
	t.Helper()
	rig.answers[key] = answer
	first = keyedRequest(t, rig.handler, rig.method, rig.target, keptReplayBody, "alice", key)
	return first, keyedRequest(t, rig.handler, rig.method, rig.target, keptReplayBody, "alice", key)
}

// servedRouteOf is the route the route table of served mounts at method and pattern.
func servedRouteOf(served *server, method, pattern string) (apiRoute, bool) {
	for _, route := range served.routes() {
		if route.Method == method && route.Pattern == pattern {
			return route, true
		}
	}
	return apiRoute{}, false
}

// keep writes the row of a key whose first request answered status with body, as an earlier build
// of Dispatch left it under application/json, and answers the repeat of that key.
func (rig *keptReplayRig) keep(t *testing.T, key string, status int, body string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.keepAs(t, key, status, body, "application/json")
}

// keepAs is keep for a first answer served as contentType.
func (rig *keptReplayRig) keepAs(t *testing.T, key string, status int, body, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	request := jsonRequest(t, rig.method, rig.target, keptReplayBody, keptReplayPathValues(rig.pattern, rig.target))
	holdRequestKey(t, rig.database, heldKey{login: "alice", key: key, status: &status, request: request, pattern: rig.pattern})
	headers, err := json.Marshal(http.Header{"Content-Type": {contentType}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update request_keys set response = $3, headers = $4
		where login = $1 and idempotency_key = $2
	`, "alice", key, []byte(body), headers); err != nil {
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

// replayedRefusal is the code and the message a replayed refusal carries, and the members its body
// holds beside them, of a replay served as contentType.
func replayedRefusal(t *testing.T, response *httptest.ResponseRecorder, contentType string) (code, message string, members []string) {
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
	if got := response.Header().Get("Content-Type"); !strings.HasPrefix(got, contentType) {
		t.Errorf("the replay's Content-Type = %q, want %s", got, contentType)
	}
	return code, message, members
}

func TestAKeptRefusalIsReplayedWithoutUpstreamText(t *testing.T) {
	t.Parallel()
	const canary = plantedCredential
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
		declared := readCapturedAnswer(t, "broker-refusals", "decide-on-broker-page.http").withJSON(t, func(body map[string]any) {
			body["error"] = body["error"].(string) + ": " + plantedUpstreamText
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
				code, message, members := replayedRefusal(t, response, "application/json")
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
				code, message, _ := replayedRefusal(t, response, apirefusal.ProblemContentType)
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
		code, message, members := replayedRefusal(t, response, "application/json")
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

// A refusal a build before the problem form kept under a key of a route the rules of /api/v2 bind
// is {code, error} and its members, under application/json. Its replay answers it as this build
// answers that refusal: an RFC 9457 problem (apirefusal.ProblemOf) of its stored code and status,
// with every member it holds, under application/problem+json, beside Idempotency-Replayed. A kept
// problem, and a kept body that is no refusal object, replay byte for byte under the type they were
// kept with, and the same kept refusal of a /api/v1 route keeps its bytes.
func TestAKeptV2RefusalOfAnEarlierBuildIsReplayedAsAProblem(t *testing.T) {
	t.Parallel()
	const typeBase = "https://cybermonklabs.github.io/legion/dispatch/reference/problems/#"
	const changed = `{"code":"ISSUE_CHANGED","error":"the issue changed since it was read"}` + "\n"
	const changedProblem = `{"type":"` + typeBase + `issue_changed","title":"Conflict","status":409,` +
		`"detail":"the issue changed since it was read","code":"ISSUE_CHANGED","error":"the issue changed since it was read"}` + "\n"
	for _, row := range []struct {
		name, key       string
		version         apiVersion
		pattern, target string
		status          int
		stored, kept    string
		want, served    string
	}{
		{
			name: "a plain refusal", key: "v2-plain", version: apiV2, pattern: "/api/v2/issues/{key}", target: "/api/v2/issues/CORE-1",
			status: http.StatusConflict, stored: changed, kept: "application/json",
			want: changedProblem, served: apirefusal.ProblemContentType,
		},
		{
			name: "a refusal with members of its own", key: "v2-rich", version: apiV2, pattern: "/api/v2/issues/{key}", target: "/api/v2/issues/CORE-1",
			status: http.StatusConflict, kept: "application/json",
			stored: `{"code":"FOREIGN_CHILD_OPEN","error":"an open child is in another project","issues":[{"key":"SIDE-1"}]}` + "\n",
			want: `{"type":"` + typeBase + `foreign_child_open","title":"Conflict","status":409,"detail":"an open child is in another project",` +
				`"code":"FOREIGN_CHILD_OPEN","error":"an open child is in another project","issues":[{"key":"SIDE-1"}]}` + "\n",
			served: apirefusal.ProblemContentType,
		},
		{
			name: "a code /api/v2 names no more", key: "v2-unnamed", version: apiV2, pattern: "/api/v2/issues/{key}", target: "/api/v2/issues/CORE-1",
			status: http.StatusTeapot, kept: "application/json",
			stored: `{"code":"TEAPOT_REFUSED","error":"m"}`,
			want:   `{"type":"` + typeBase + `teapot_refused","title":"I'm a teapot","status":418,"detail":"m","code":"TEAPOT_REFUSED","error":"m"}` + "\n",
			served: apirefusal.ProblemContentType,
		},
		{
			name: "a kept problem", key: "v2-problem", version: apiV2, pattern: "/api/v2/issues/{key}", target: "/api/v2/issues/CORE-1",
			status: http.StatusConflict, stored: changedProblem, kept: apirefusal.ProblemContentType,
			want: changedProblem, served: apirefusal.ProblemContentType,
		},
		{
			name: "a body that is no refusal object", key: "v2-page", version: apiV2, pattern: "/api/v2/issues/{key}", target: "/api/v2/issues/CORE-1",
			status: http.StatusBadGateway, stored: "<html>Bad Gateway</html>", kept: "text/html",
			want: "<html>Bad Gateway</html>", served: "text/html",
		},
		{
			name: "the same refusal on /api/v1", key: "v1-plain", version: apiV1, pattern: "/api/v1/issues/{key}", target: "/api/v1/issues/CORE-1",
			status: http.StatusConflict, stored: changed, kept: "application/json",
			want: changed, served: "application/json",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeptReplayRig(t, row.version, http.MethodPatch, row.pattern, row.target)
			response := rig.keepAs(t, row.key, row.status, row.stored, row.kept)
			if response.Code != row.status || response.Body.String() != row.want {
				t.Fatalf("the replay = %d %q, want %d %q", response.Code, response.Body, row.status, row.want)
			}
			if got := response.Header().Get("Content-Type"); got != row.served {
				t.Errorf("the replay's Content-Type = %q, want %s", got, row.served)
			}
			if !replayed(response) {
				t.Errorf("the replay carries no %s: ?1", contracts.IdempotencyReplayedHeader)
			}
		})
	}
}

// keptRefusalRoute is a route a kept refusal is replayed on: its version, its method, pattern and
// target, the form its refusals take, and whether it relays the secrets broker.
type keptRefusalRoute struct {
	version                 apiVersion
	method, pattern, target string
	form                    apirefusal.Form
	broker                  bool
}

// keptRefusalRoutes are a route of each version that relays the secrets broker and one of each
// that does not.
var keptRefusalRoutes = map[string]keptRefusalRoute{
	"v1":        {apiV1, http.MethodPost, "/api/v1/projects/{key}/results", "/api/v1/projects/CORE/results", apirefusal.V1, false},
	"v2":        {apiV2, http.MethodPatch, "/api/v2/issues/{key}", "/api/v2/issues/CORE-1", apirefusal.V2Problem, false},
	"v1-broker": {apiV1, http.MethodPost, "/api/v1/credential-requests/{id}/approve", "/api/v1/credential-requests/rec1/approve", apirefusal.V1, true},
	"v2-broker": {apiV2, http.MethodPut, "/api/v2/credential-requests/{id}/state", "/api/v2/credential-requests/rec1/state", apirefusal.V2Problem, true},
}

// keptUpstreamCode is a code a refusal is written under: the code, and the name and status it
// answers with.
type keptUpstreamCode struct {
	code   apicode.Code
	name   string
	status int
}

// upstreamTextCodes are the codes whose kept refusal can carry upstream text on route, as its
// writer answers each: the codes of upstreamRefusalMessages its version answers on any route, and
// on a route that relays the broker each code the broker answers, which /api/v1 relays under the
// broker's name and status (apicode.Relayed) and /api/v2 answers under the code a call declares.
func upstreamTextCodes(route keptRefusalRoute) []keptUpstreamCode {
	var codes []keptUpstreamCode
	for code := range upstreamRefusalMessages {
		if name, status, answers := apirefusal.VersionPair(route.form, code); answers {
			codes = append(codes, keptUpstreamCode{code, name, status})
		}
	}
	if !route.broker {
		return codes
	}
	if route.version == apiV2 {
		for code := range brokerFixedMessages {
			codes = append(codes, keptUpstreamCode{code, code.Name(), code.Status()})
		}
		return codes
	}
	relayed := map[keptUpstreamCode]bool{}
	relay := func(name string, status int) {
		relayed[keptUpstreamCode{apicode.Relayed(name, status), name, status}] = true
	}
	for code := range brokerFixedMessages {
		relay(code.Name(), code.Status())
	}
	for _, account := range brokerAccountRefusals {
		relay(account.Refusal.Code.Name(), account.BrokerStatus)
	}
	relay(apicode.NotFound.Name(), http.StatusNotFound)
	for code := range relayed {
		codes = append(codes, code)
	}
	return codes
}

// A non-2xx answer this build answered under a key is kept with the mark that this build kept it,
// whatever wrote it: the refusal's writer, or the refusal's bytes written past the writer, which no
// note of a refusal reaches. The key's repeat is answered the first answer's status, Content-Type
// and bytes on both versions, under each code whose kept refusal can carry upstream text, in words
// of this build's own that the rule for an unmarked row rewrites. The mark never reaches the
// client. An unmarked row, which an earlier build kept, under such a code replays as stored where
// its message is one that build wrote itself (on /api/v2 as the problem of its code, status and
// message), and is rewritten in any other words under the same code, with none of them.
func TestAKeptRefusalThisBuildWroteReplaysAsAnswered(t *testing.T) {
	t.Parallel()
	everywhere := []string{"v1", "v2", "v1-broker", "v2-broker"}
	brokers := []string{"v1-broker", "v2-broker"}
	// Each message the build before the mark wrote itself under a code whose kept refusal can
	// carry upstream text, a value in place of each verb, and the routes the code carries such
	// text on.
	ownWords := []struct {
		code    apicode.Code
		message string
		routes  []string
	}{
		{apicode.AgentSecretsUnavailable, "the secrets broker is unreachable", everywhere},
		{apicode.BrowserSignInRequired, "this request presents a box sign-in token with approve; sign in to Dispatch in a browser to use this credential route", brokers},
		{apicode.EnvoyUnavailable, "ENVOY_URL is not configured", everywhere},
		{apicode.EnvoyUnavailable, "envoy listener: ENVOY_URL is not configured", everywhere},
		{apicode.EnvoyUnavailable, "ENVOY_URL is not configured, so Dispatch cannot tell whether session ses_a (Reviewer) is still working", everywhere},
		{apicode.EnvoyUnavailable, "the Envoy listener did not answer, so Dispatch cannot tell which routes reach a live session; route_status=unknown lists the routed issues", everywhere},
		{apicode.EnvoyUnavailable, "the Envoy listener cannot yet read which sessions replaced ses_a, so Dispatch cannot tell whether this session may answer this delivery", everywhere},
		{apicode.EnvoyUnavailable, "Dispatch is still recording delivery attempt 2", everywhere},
		{apicode.EnvoyUnavailable, "the listener does not name this session as the current role holder", everywhere},
		{apicode.EnvoyUnavailable, "the listener could not yet confirm the role delivery handover", everywhere},
		{apicode.EnvoyUnavailable, "the listener has not confirmed the role delivery handover", everywhere},
		{apicode.InternalError, "internal server error", brokers},
		{apicode.InvalidDecision, "request body must be a JSON object", brokers},
		{apicode.NotFound, "not found", []string{"v1-broker"}},
		{apicode.RequestTooLarge, "request body exceeds the size limit", brokers},
		{apicode.RequestTooLarge, "request body exceeds 1048576 bytes", brokers},
	}
	for routeName, route := range keptRefusalRoutes {
		t.Run(routeName, func(t *testing.T) {
			t.Parallel()
			rig := newKeptReplayRig(t, route.version, route.method, route.pattern, route.target)
			for _, written := range upstreamTextCodes(route) {
				// A 401, a 408 and a 429 are never a key's answer; a 5xx is where the run kept its
				// failure, as each handler below does.
				if !storedStatus(written.status, true) {
					continue
				}
				words := "this build's own words under " + written.name + ", naming acme/widgets and its branch main"
				passed := keptRefusalBody(t, written.name, words)
				for _, answer := range []struct {
					key   string
					write http.HandlerFunc
				}{
					{fmt.Sprintf("marked-%s-%d", written.name, written.status), func(w http.ResponseWriter, r *http.Request) {
						keepKeyedFailure(r.Context())
						apirefusal.Write(w, r, requestRefusalForm(r), written.code, words)
					}},
					{fmt.Sprintf("bytes-%s-%d", written.name, written.status), func(w http.ResponseWriter, r *http.Request) {
						keepKeyedFailure(r.Context())
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(written.status)
						_, _ = io.WriteString(w, passed)
					}},
				} {
					key := answer.key
					first, repeat := rig.answerTwice(t, key, answer.write)
					if code, _ := refusalOf(t, first); first.Code != written.status || code != written.name {
						t.Fatalf("%s: this build answered %d %s, want %d %s", key, first.Code, first.Body, written.status, written.name)
					}
					if repeat.Code != first.Code || repeat.Header().Get("Content-Type") != first.Header().Get("Content-Type") ||
						repeat.Body.String() != first.Body.String() {
						t.Errorf("%s: the repeat = %d %s %q, want the first answer %d %s %q", key,
							repeat.Code, repeat.Header().Get("Content-Type"), repeat.Body, first.Code, first.Header().Get("Content-Type"), first.Body)
					}
					if !replayed(repeat) {
						t.Errorf("%s: the repeat carries no %s: ?1", key, contracts.IdempotencyReplayedHeader)
					}
					for header := range repeat.Header() {
						if strings.Contains(header, " ") {
							t.Errorf("%s: the repeat carries the stored value %q", key, header)
						}
					}
				}
			}
			rewritten := map[apicode.Code]string{}
			for i, own := range ownWords {
				if !slices.Contains(own.routes, routeName) {
					continue
				}
				name, status, answers := apirefusal.VersionPair(route.form, own.code)
				if !answers {
					continue
				}
				if _, seen := rewritten[own.code]; !seen {
					rewritten[own.code] = own.message + ": " + plantedUpstreamText
				}
				key := fmt.Sprintf("own-%d", i)
				stored := keptRefusalBody(t, name, own.message)
				replay := rig.keep(t, key, status, stored)
				if route.form != apirefusal.V2Problem {
					if replay.Code != status || replay.Body.String() != stored {
						t.Errorf("%s: an earlier build's own words replayed %d %q, want %d %q", key, replay.Code, replay.Body, status, stored)
					}
					continue
				}
				if code, message, _ := replayedRefusal(t, replay, apirefusal.ProblemContentType); replay.Code != status || code != name || message != own.message {
					t.Errorf("%s: an earlier build's own words replayed %d %s, want the problem of %d %s %q", key, replay.Code, replay.Body, status, name, own.message)
				}
			}
			for code, words := range rewritten {
				name, status, _ := apirefusal.VersionPair(route.form, code)
				key := "other-words-" + name
				stored := keptRefusalBody(t, name, words)
				replay := rig.keep(t, key, status, stored)
				contentType := "application/json"
				if route.form == apirefusal.V2Problem {
					contentType = apirefusal.ProblemContentType
				}
				replayedCode, message, _ := replayedRefusal(t, replay, contentType)
				if replay.Code != status || replayedCode != name || message == words || strings.Contains(replay.Body.String(), plantedCredential) {
					t.Errorf("%s: other words under an earlier build's code replayed %d %s, want %d %s in Dispatch's fixed words", key, replay.Code, replay.Body, status, name)
				}
			}
		})
	}
}

// keptRefusalBody is a refusal named name with message as a build kept it: {code, error} and the
// newline its writer ends a body with.
func keptRefusalBody(t *testing.T, name, message string) string {
	t.Helper()
	body, err := json.Marshal(apirefusal.ErrorBody{Code: name, Error: message})
	if err != nil {
		t.Fatal(err)
	}
	return string(body) + "\n"
}

// An entry of unmarkedOwnWords stands for its messages with a value in place of each %s and %d.
// Any other verb, or a lone %, would stand in its pattern as its own characters and match no
// message the entry was written for, so ownWordsPatterns refuses the entry.
func TestAnOwnWordsEntryWithAnotherVerbIsRefused(t *testing.T) {
	t.Parallel()
	for _, entry := range []struct {
		format, message string
		refused         bool
	}{
		{"Dispatch is still recording delivery attempt %d of %s", "Dispatch is still recording delivery attempt 2 of ses_a", false},
		{"the listener cannot read %q", "", true},
		{"%v is not configured", "", true},
		{"request body exceeds %5d bytes", "", true},
		{"100%% of the body", "", true},
		{"cut off at 100%", "", true},
	} {
		pattern, refusal := ownWordsPatternOf(apicode.EnvoyUnavailable, entry.format)
		switch {
		case entry.refused && refusal == nil:
			t.Errorf("ownWordsPatterns took %q as the pattern %s, which matches no message the entry stands for", entry.format, pattern)
		case !entry.refused && refusal != nil:
			t.Errorf("ownWordsPatterns refused %q: %v", entry.format, refusal)
		case !entry.refused && !pattern.MatchString(entry.message):
			t.Errorf("the pattern %s of %q does not match %q", pattern, entry.format, entry.message)
		}
	}
}

// ownWordsPatternOf is the pattern ownWordsPatterns makes of an entry of code holding format
// alone, or what it panicked with where it refused the entry.
func ownWordsPatternOf(code apicode.Code, format string) (pattern *regexp.Regexp, refusal any) {
	defer func() { refusal = recover() }()
	return ownWordsPatterns(map[apicode.Code][]string{code: {format}})[code], nil
}
