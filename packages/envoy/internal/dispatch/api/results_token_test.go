// results_token_test.go holds Dispatch to its results list: a results token - one the secrets
// broker minted from a result entry for one CI run, the scope results alone beside the project
// scope results, a person, one project and the run - reaches the routes whose declarations state
// ResultsScope and the caller-introspection routes. Every other row of the table, every other
// /api/v2 row among them, GET /ws/live and GET /ws/doc/{room} answer it 403 RESULTS_ONLY_TOKEN
// before the route's handler, before the sign-in check and before its Idempotency-Key is read
// (refuseLimitedToken). The walks send the read-only walks' probes (readOnlyWalkToken.probe) with
// this token and this list (limitedToken); the read-only token is held to the read class instead
// (read_only_token_test.go).
package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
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

func (c *brokerCaller) presentingProbe(t *testing.T, route apiRoute, token string) *http.Request {
	t.Helper()
	return readOnlyWalkToken{token: token}.probe(t, c, route)
}

// (withinProjectScope) finds the project the token names. The results write answers the mounted
func resultsLimitedToken() limitedToken {
	return limitedToken{
		kind:    "a results token",
		answer:  func(jkt string) ciphertoken.Introspection { return resultsOnlyToken(jkt, resultsTokenProject) },
		listed:  func(route apiRoute) bool { return route.ResultsScope || route.CallerIntrospection },
		refusal: apicode.ResultsOnlyToken.Name(),
		listAnswers: map[string]limitedAnswer{
			"POST /api/v1/projects/{key}/results": {http.StatusBadRequest, "RESULT_INPUT"},
			"GET /api/v2/openapi":                 {http.StatusOK, ""},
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

	walked, listed, refusedV2, markedV2 := 0, 0, 0, 0
	for _, route := range readOnlyTable() {
		name := route.Method + " " + route.Pattern
		if route.Version == apiV2 && route.CallerIntrospection {
			markedV2++
		}
		ran := 0
		route.replaceHandler(func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusNoContent)
		})
		mux := http.NewServeMux()
		mux.Handle(name, rig.served.routeHandler(route))
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, caller.presentingProbe(t, route, presented))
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
	if v2 := len(rig.served.routeIndexV2); refusedV2 != v2-markedV2 {
		t.Fatalf("%d /api/v2 rows refused %s, want %d mounted rows less %d caller-introspection rows", refusedV2, token.kind, v2, markedV2)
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
	for _, route := range readOnlyTable() {
		name := route.Method + " " + route.Pattern
		response := rig.serve(caller.presentingProbe(t, route, presented))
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
// If this test fails because it is brittle, delete it.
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
