package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func registeredPatterns(t *testing.T) []string {
	t.Helper()
	served := (&server{}).routes()
	if len(served) == 0 {
		t.Fatal("the server's table holds no route: the test read nothing")
	}
	patterns := make([]string, 0, len(served))
	for _, route := range served {
		patterns = append(patterns, route.pattern)
	}
	return patterns
}

type routeAnswer struct {
	pattern string
	id      AnswerID
}

var answersWritten = struct {
	mu    sync.Mutex
	pairs map[routeAnswer]bool
}{pairs: map[routeAnswer]bool{}}

func init() {
	answerWritten = func(pattern string, id AnswerID) {
		answersWritten.mu.Lock()
		defer answersWritten.mu.Unlock()
		answersWritten.pairs[routeAnswer{pattern: pattern, id: id}] = true
	}
}

func routeAnswerProblems() []string {
	answersWritten.mu.Lock()
	defer answersWritten.mu.Unlock()
	return routeAnswerProblemsOf(answersWritten.pairs)
}

func routeAnswerProblemsOf(pairs map[routeAnswer]bool) []string {
	routes := map[AnswerID][]string{}
	for _, answer := range Answers() {
		routes[answer.ID] = answer.Routes
	}
	problems := []string{}
	removed := RemovedRoutes()
	for pair := range pairs {
		if pair.pattern == "" || pair.id == AnswerRefusal {
			continue
		}
		if _, retired := removed[pair.pattern]; retired {
			problems = append(problems, fmt.Sprintf("%s wrote the answer %s, but a removed route may write only a refusal", pair.pattern, pair.id))
			continue
		}
		if pair.id == answerUnparsed {
			continue
		}
		if pair.id == AnswerObservedState {
			if pair.pattern != observedStateDoor {
				problems = append(problems, fmt.Sprintf(
					"%s wrote the answer %s, whose one door is %s", pair.pattern, pair.id, observedStateDoor))
			}
			continue
		}
		declared, named := routes[pair.id]
		if !named {
			problems = append(problems, fmt.Sprintf(
				"%s wrote the answer %s, which answers.go's Answers has no row for", pair.pattern, pair.id))
			continue
		}
		if !slices.Contains(declared, pair.pattern) {
			problems = append(problems, fmt.Sprintf(
				"%s wrote the answer %s, whose Routes name %v and not that door: the body was shaped to a contract that door never declared",
				pair.pattern, pair.id, declared))
		}
	}
	slices.Sort(problems)
	return problems
}

func TestTheAnswerCensusRejectsASuccessOnARemovedRoute(t *testing.T) {
	t.Parallel()
	const route, signoff = "POST /legion/v1/phase/retry", "POST /legion/v1/signoff"
	problems := routeAnswerProblemsOf(map[routeAnswer]bool{
		{pattern: route, id: AnswerEmptyObject}:   true,
		{pattern: route, id: AnswerRefusal}:       true,
		{pattern: signoff, id: AnswerEmptyObject}: true,
	})
	if len(problems) != 1 || !strings.Contains(problems[0], route) || !strings.Contains(problems[0], string(AnswerEmptyObject)) {
		t.Fatalf("answer census problems = %v, want only the success on %s", problems, route)
	}
}

const observedStateDoor = "GET /legion/v1/state"

func askedPattern(pattern string) (method, target string) {
	method, target, found := strings.Cut(pattern, " ")
	if !found {
		return http.MethodGet, "/legion/v1/no-such-route"
	}
	target = strings.ReplaceAll(target, "{key}", "LEGION-208")
	target = strings.ReplaceAll(target, "{token}", "legion-legion-legion-208-implementer")
	return method, target
}

// If this test fails because it is brittle, delete it.
func TestEveryAnswerStatesTheDaemonsContract(t *testing.T) {
	t.Parallel()
	want := strconv.Itoa(DaemonAPIVersion())
	server := NewServer("127.0.0.1", 8437, Options{State: fakeSource{}, StateTransactions: &fakeStateTransactions{tx: &fakeTx{}}})

	if _, wrapped := server.Handler.(statingContract); !wrapped {
		t.Fatalf("the server's handler is %T, want the mux wrapped in statingContract: the wrapper, and not the list below, is what makes a route that misses the header impossible", server.Handler)
	}

	for _, pattern := range registeredPatterns(t) {
		t.Run(pattern, func(t *testing.T) {
			method, target := askedPattern(pattern)
			recorder := httptest.NewRecorder()

			server.Handler.ServeHTTP(recorder, httptest.NewRequest(method, target, nil))

			if got := recorder.Header().Get(daemonContractHeader); got != want {
				t.Errorf("%s answered %d with %s %q, want %q", pattern, recorder.Code, daemonContractHeader, got, want)
			}
		})
	}

	t.Run("a known path asked with the wrong method", func(t *testing.T) {
		recorder := httptest.NewRecorder()

		server.Handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/legion/v1/state", nil))

		if got := recorder.Header().Get(daemonContractHeader); got != want {
			t.Errorf("a wrong-method request answered %d with %s %q, want %q", recorder.Code, daemonContractHeader, got, want)
		}
	})
}
