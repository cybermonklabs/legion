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

// registeredPatterns is every pattern NewServer registers on its mux, as it registers them, read
// from the server's routes() table, the one table NewServer registers.
//
// It is not what makes the header ride on every answer, and a case below says so by reading the
// server's own Handler: the mux is wrapped in statingContract, which sets the header before any
// route of the mux runs, so a route that misses it cannot exist.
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

// routeAnswer is one pair a write of this package made: the pattern of the route that wrote a
// body, and the id of the answer it wrote it under.
type routeAnswer struct {
	pattern string
	id      AnswerID
}

// answersWritten is every such pair the tests of this package have made. Every write goes
// through writeAnswerFrom, which tells answerWritten (shaping.go), and the hook is set here for
// the whole run: a route's own tests drive it to its success body, which no case of this file
// could reach on its own, and the pairs they make are read once the run ends
// (routeAnswerProblems, called by TestMain).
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

// routeAnswerProblems is every pair this run made that the table does not name: a door writing
// an id whose Routes do not name that door. It is what the registration case above cannot say,
// and it is the census that catches the operator compaction door's AnswerCompact.
//
// Three kinds of pair are no finding. A write with no pattern is a handler a test called
// directly rather than through the mux, which names no route to hold. AnswerRefusal has no
// route of its own: every door refuses, and the table says so with an empty Routes. And
// answerUnparsed is no row of the table at all, being the bodies no plugin parses.
//
// AnswerObservedState is no row of the table either, since no plugin parses it, and it has one
// door, the state route it is a view of (observedStateDoor): a write of it from any other door is
// a finding.
func routeAnswerProblems() []string {
	answersWritten.mu.Lock()
	defer answersWritten.mu.Unlock()
	routes := map[AnswerID][]string{}
	for _, answer := range Answers() {
		routes[answer.ID] = answer.Routes
	}
	problems := []string{}
	for pair := range answersWritten.pairs {
		if pair.pattern == "" || pair.id == AnswerRefusal || pair.id == answerUnparsed {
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

// observedStateDoor is the one route that writes the observed view (AnswerObservedState): the
// state route, asked with `?view=observed`.
const observedStateDoor = "GET /legion/v1/state"

// askedPattern is the method and the target one pattern is asked with: a wildcard stands for a
// value a route of that shape is asked with, and the catch-all pattern for a path no route of
// this daemon has.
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
// Every answer of this daemon states the contract it was written at, whatever the route and
// whatever the answer: the wrapper sets the header before the mux chooses a route, so a success,
// a refusal, the catch-all's 404 and a known path asked with the wrong method all carry it.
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
