// results_token_test.go holds Dispatch to its results list: a results token - one the secrets
// broker minted from a result entry for one CI run, the scope results alone beside the project
// scope results, a person, one project and the run - reaches the routes whose declarations state
// ResultsScope and the caller-introspection routes. Every other route and both sockets answer it
// 403 RESULTS_ONLY_TOKEN before the handler, sign-in check and Idempotency-Key (refuseLimitedToken).
// The walks send the read-only walks' probes (readOnlyWalkToken.probe) with
// this token and this list (limitedToken); the read-only token is held to the read class instead
// (read_only_token_test.go).
package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// resultsTokenProject is the project the walks' results token writes the results of: the
// project routeProbePath fills a {key} with, so the listed row's project check finds it.
const resultsTokenProject = "TEST"

// resultsOnlyToken is the broker's answer for a result entry's token
// (BROKER_EXCHANGE_RESULT_WORKFLOWS): live, bound to jkt, the scope results alone beside the
// project scope results, the person and the project the entry names, the session of its
// workflow, and the run it was minted for.
func resultsOnlyToken(jkt, project string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      "ci-results:example-org/example-repo/.github/workflows/ci-results.yaml",
		Person:       "ada@example.com",
		ProjectScope: ciphertoken.ProjectScopeResults,
		Projects:     []string{project},
		Scope:        ciphertoken.ScopeResults,
		CI: &ciphertoken.CIRun{
			Repository: "example-org/example-repo", WorkflowRef: "example-org/example-repo/.github/workflows/ci-results.yaml@refs/heads/topic",
			Ref: "refs/heads/topic", SHA: "0123456789abcdef0123456789abcdef01234567", JobWorkflowSHA: "0123456789abcdef0123456789abcdef01234567", EventName: "push",
			RunID: "7", RunAttempt: "1", RunnerEnvironment: "github-hosted", CheckRunID: "97",
		},
		ExpiresAt:  time.Now().Add(time.Hour).Unix(),
		ClientID:   ciphertoken.ExchangeClientID,
		Thumbprint: jkt,
	}
}

// limitedAnswer is what a listed row answers the mounted walk: its handler's own status and code,
// which a request the gate refused could not carry.
type limitedAnswer struct {
	status int
	code   string
}

// limitedToken is a broker token Dispatch serves on a list of its own, the routes whose
// declarations state its mark, and on caller-introspection routes. Every other row of both
// versions and both sockets answer 403 before the handler runs. The two walks take a results
// token (apiRoute.ResultsScope, a route file's routeDecl.ResultsScope), which refuseLimitedToken
// holds to its list and the caller-introspection routes.
type limitedToken struct {
	// kind names the token in a failure: "a results token".
	kind string
	// answer is what the broker answers for the token, bound to the caller's key.
	answer func(jkt string) ciphertoken.Introspection
	// listed reads the mark a route's declaration states when the token may call it.
	listed func(apiRoute) bool
	// refusal is the code every other row answers the token with, under 403 and no challenge.
	refusal string
	// listAnswers is what each listed row answers the mounted walk.
	listAnswers map[string]limitedAnswer
	// seed prepares the rig's store, so a listed row's chain reaches its handler.
	seed func(t *testing.T, rig *brokerTokenRig)
}

// presentingProbe uses a separate Idempotency-Key for each route: admitted writes are different
// requests even when the token and body are the same.
func (c *brokerCaller) presentingProbe(t *testing.T, route apiRoute, token string, index int) *http.Request {
	t.Helper()
	request := readOnlyWalkToken{token: token}.probe(t, c, route)
	request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("results-probe-%d", index))
	return request
}

// resultsLimitedToken is the results token as the walks take it: one of project TEST, the
// project a probe's {key} names, which the seed creates, so the listed row's project check
// (withinProjectScope) finds the project the token names. The results write answers the mounted
// walk's probe body, which names actor, 400 RESULT_INPUT: the handler's own answer. The OpenAPI
// document answers 200.
func resultsLimitedToken() limitedToken {
	return limitedToken{
		kind:    "a results token",
		answer:  func(jkt string) ciphertoken.Introspection { return resultsOnlyToken(jkt, resultsTokenProject) },
		listed:  func(route apiRoute) bool { return route.ResultsScope || route.CallerIntrospection },
		refusal: apicode.ResultsOnlyToken.Name(),
		listAnswers: map[string]limitedAnswer{
			"POST /api/v1/projects/{key}/results":      {http.StatusBadRequest, "RESULT_INPUT"},
			"POST /api/v2/projects/{key}/test-reports": {http.StatusBadRequest, "RESULT_INPUT"},
			"GET /api/v2/openapi":                      {http.StatusOK, ""},
		},
		seed: func(t *testing.T, rig *brokerTokenRig) {
			t.Helper()
			if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": resultsTokenProject, "name": "Test"}); created.Code != http.StatusCreated {
				t.Fatalf("create project %s: status=%d body=%s", resultsTokenProject, created.Code, created.Body.String())
			}
		},
	}
}

// walkEveryChainWith builds every row's own chain as register does (routeHandler), with the row's
// handler replaced by a recorder, and sends each the token with a body and a valid
// Idempotency-Key. Each caller-introspection route and each route on the token's list runs its
// handler once and is a row the walk names an answer for (listAnswers). Other routes answer 403
// with the token's refusal and never run their handlers. The list or caller-introspection class
// growing fails the walk until it names the row too, and a row the walk names that no longer
// states either mark fails it as well.
// GET /ws/live is walked the same way through its own chain (liveSocketHandler), with the socket
// replaced. A row is counted once its assertions have run, and the count is held to the rows the
// registered server mounts in both versions (its two route indexes, one entry a row), so a walk
// that skipped a row, or walked none, or walked no /api/v2 row, fails.
func walkEveryChainWith(t *testing.T, token limitedToken) {
	t.Helper()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	if token.seed != nil {
		token.seed(t, rig)
	}
	caller := newBrokerCaller(t)
	const presented = "a-limited-token-walking-every-chain"
	rig.broker.Says(presented, token.answer(caller.jkt))

	walked, listed, refusedV2 := 0, 0, 0
	for index, route := range readOnlyTable() {
		name := route.Method + " " + route.Pattern
		ran := 0
		route.Handler = func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusNoContent)
		}
		// Through a mux of the row's own pattern, as register mounts it, so the chain reads the
		// path values its project check and its handler read (r.PathValue).
		mux := http.NewServeMux()
		mux.Handle(name, rig.served.routeHandler(route))
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, caller.presentingProbe(t, route, presented, index))
		if token.listed(route) {
			listed++
			if _, known := token.listAnswers[name]; !known {
				t.Errorf("%s is on the list of %s and the walk names no answer for it", name, token.kind)
			}
			if ran != 1 || response.Code != http.StatusNoContent {
				t.Errorf("%s is on the list of %s, and its handler ran %d times (status=%d body=%s), want once",
					name, token.kind, ran, response.Code, response.Body.String())
			}
		} else {
			if ran != 0 {
				t.Errorf("%s ran its handler %d times for %s, want none", name, ran, token.kind)
			}
			if why := notTheGatesRefusal(response, token.refusal, ""); why != "" {
				t.Errorf("%s %s for %s, want 403 %s", name, why, token.kind, token.refusal)
			}
			if route.Version == apiV2 {
				refusedV2++
			}
		}
		walked++
	}

	socketOpened := 0
	live := rig.served.liveSocketHandler(func(http.ResponseWriter, *http.Request) { socketOpened++ })
	response := httptest.NewRecorder()
	live.ServeHTTP(response, caller.presenting(t, http.MethodGet, liveSocketPattern, presented, nil))
	if socketOpened != 0 {
		t.Errorf("GET %s opened the socket %d times for %s, want none", liveSocketPattern, socketOpened, token.kind)
	}
	if why := notTheGatesRefusal(response, token.refusal, ""); why != "" {
		t.Errorf("GET %s %s for %s, want 403 %s", liveSocketPattern, why, token.kind, token.refusal)
	}

	if mounted := len(rig.served.routeIndex) + len(rig.served.routeIndexV2); walked == 0 || walked != mounted {
		t.Fatalf("walked %d rows, want every one of the %d the server mounts in both versions", walked, mounted)
	}
	listedV2 := 0
	for name := range token.listAnswers {
		if strings.Contains(name, " /api/v2/") {
			listedV2++
		}
	}
	if v2 := len(rig.served.routeIndexV2); refusedV2 != v2-listedV2 {
		t.Fatalf("%d /api/v2 rows refused %s, want %d mounted rows less %d listed routes", refusedV2, token.kind, v2, listedV2)
	}
	if listed != len(token.listAnswers) {
		t.Fatalf("%d rows state the mark of %s, want the %d the walk names an answer for (%v)", listed, token.kind, len(token.listAnswers), token.listAnswers)
	}
	t.Logf("walked %d rows of the table (test hooks in) and GET %s with %s: %d listed, %d refused (%d of them /api/v2), every refusal %s",
		walked, liveSocketPattern, token.kind, listed, walked-listed+1, refusedV2, token.refusal)
}

// walkTheMountedServerWith walks the server register mounted, test hooks in, with the token:
// every row that is neither listed nor marked for caller introspection, every other /api/v2
// row among them, GET /ws/live and GET /ws/doc/{room} answer 403 with its refusal, the document
// socket as the live socket does; and each listed row answers its handler's own answer
// (listAnswers). A row is counted once its assertions have run, and the count is held to the rows
// the registered server mounts in both versions, as the chain walk's is.
func walkTheMountedServerWith(t *testing.T, token limitedToken) {
	t.Helper()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	if token.seed != nil {
		token.seed(t, rig)
	}
	caller := newBrokerCaller(t)
	const presented = "a-limited-token-walking-the-mounted-server"
	rig.broker.Says(presented, token.answer(caller.jkt))

	walked := 0
	for index, route := range readOnlyTable() {
		name := route.Method + " " + route.Pattern
		response := rig.serve(caller.presentingProbe(t, route, presented, index))
		if !token.listed(route) {
			if why := notTheGatesRefusal(response, token.refusal, ""); why != "" {
				t.Errorf("%s %s for %s, want 403 %s", name, why, token.kind, token.refusal)
			}
		} else if want, known := token.listAnswers[name]; !known {
			t.Errorf("%s is on the list of %s and the walk says nothing of what it answers", name, token.kind)
		} else if response.Code != want.status || (want.code != "" && gateRefusalOf(response).Code != want.code) {
			t.Errorf("%s answered %s %d %s, want its handler's %d %s", name, token.kind, response.Code, response.Body.String(), want.status, want.code)
		}
		walked++
	}

	// Name the report route independently of the mounted table so an absent mount cannot pass the walk.
	path := "/api/v2/projects/" + resultsTokenProject + "/test-reports"
	report := rig.serve(caller.presenting(t, http.MethodPost, path, presented, map[string]any{
		"repository": "example-org/example-repo", "commit": "0123456789abcdef0123456789abcdef01234567",
		"run_id": 7, "run_attempt": 2, "run_kind": "main", "tests": []any{},
	}))
	if report.Code != http.StatusForbidden || gateRefusalOf(report).Code != "CHECK_RUN_NOT_THE_RUNS" {
		t.Errorf("POST %s with another attempt answered %d %s, want 403 CHECK_RUN_NOT_THE_RUNS from the report handler",
			path, report.Code, report.Body.String())
	}

	live := rig.serve(caller.presenting(t, http.MethodGet, liveSocketPattern, presented, nil))
	if why := notTheGatesRefusal(live, token.refusal, ""); why != "" {
		t.Errorf("GET %s %s for %s, want 403 %s", liveSocketPattern, why, token.kind, token.refusal)
	}
	room := "/ws/doc/00000000-0000-0000-0000-000000000001"
	if why := notTheGatesRefusal(rig.serve(caller.presenting(t, http.MethodGet, room, presented, nil)), token.refusal, ""); why != "" {
		t.Errorf("GET %s %s for %s, want 403 %s, as GET %s answers it", room, why, token.kind, token.refusal, liveSocketPattern)
	}

	if mounted := len(rig.served.routeIndex) + len(rig.served.routeIndexV2); walked == 0 || walked != mounted {
		t.Fatalf("walked %d rows, want every one of the %d the server mounts in both versions", walked, mounted)
	}
	t.Logf("walked %d rows of the mounted table (test hooks in), GET %s and GET /ws/doc/{room} with %s", walked, liveSocketPattern, token.kind)
}

// TestEveryRowTheResultsListDoesNotNameRefusesAResultsTokenBeforeItsHandler: a results token
// reaches the handler of the results write and of the caller-introspection routes, and no socket.
func TestEveryRowTheResultsListDoesNotNameRefusesAResultsTokenBeforeItsHandler(t *testing.T) {
	t.Parallel()
	walkEveryChainWith(t, resultsLimitedToken())
}

// TestTheMountedServerServesAResultsTokenOnTheResultsListAlone: the mounted server answers a
// results token 403 RESULTS_ONLY_TOKEN on every row but the listed one and the caller-introspection
// routes, whose handlers answer it.
func TestTheMountedServerServesAResultsTokenOnTheResultsListAlone(t *testing.T) {
	t.Parallel()
	walkTheMountedServerWith(t, resultsLimitedToken())
}
