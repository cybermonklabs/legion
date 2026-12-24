// (refuseLimitedToken). The walks send the read-only walks' probes (readOnlyWalkToken.probe) with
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

const resultsTokenProject = "TEST"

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
		ValidFor:   new(int64(8)),
		ClientID:   ciphertoken.ExchangeClientID,
		Thumbprint: jkt,
	}
}

type limitedAnswer struct {
	status int
	code   string
}

// token (apiRoute.ResultsScope, a route file's routeDecl.ResultsScope), which refuseLimitedToken
type limitedToken struct {
	kind        string
	answer      func(jkt string) ciphertoken.Introspection
	listed      func(apiRoute) bool
	refusal     string
	listAnswers map[string]limitedAnswer
	seed        func(t *testing.T, rig *brokerTokenRig)
}

func (c *brokerCaller) presentingProbe(t *testing.T, route apiRoute, token string, index int) *http.Request {
	t.Helper()
	request := readOnlyWalkToken{token: token}.probe(t, c, route)
	request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("results-probe-%d", index))
	return request
}

// (withinProjectScope) finds the project the token names. The results write answers the mounted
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

	room := "/ws/doc/00000000-0000-0000-0000-000000000001"
	for _, socket := range []struct {
		path  string
		chain func(http.HandlerFunc) http.Handler
	}{
		{liveSocketPattern, rig.served.liveSocketHandler},
		{room, func(serve http.HandlerFunc) http.Handler {
			return rig.served.documentSocketHandler(socketStandIn(serve))
		}},
	} {
		socketOpened := 0
		response := httptest.NewRecorder()
		socket.chain(func(http.ResponseWriter, *http.Request) { socketOpened++ }).ServeHTTP(response, caller.presenting(t, http.MethodGet, socket.path, presented, nil))
		if socketOpened != 0 {
			t.Errorf("GET %s opened the socket %d times for %s, want none", socket.path, socketOpened, token.kind)
		}
		if why := notTheGatesRefusal(response, token.refusal, ""); why != "" {
			t.Errorf("GET %s %s for %s, want 403 %s", socket.path, why, token.kind, token.refusal)
		}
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

// If this test fails because it is brittle, delete it.
func TestEveryRowTheResultsListDoesNotNameRefusesAResultsTokenBeforeItsHandler(t *testing.T) {
	t.Parallel()
	walkEveryChainWith(t, resultsLimitedToken())
}

func TestTheMountedServerServesAResultsTokenOnTheResultsListAlone(t *testing.T) {
	t.Parallel()
	walkTheMountedServerWith(t, resultsLimitedToken())
}
