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

	"github.com/sjawhar/legion/daemon/internal/claim"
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

// Every route an answer of the table names is a route this server registers. An answer's Routes
// say which doors write that answer, and a door shapes its body by the answer id it writes
// (shapeAnswer), so a door writing an id whose Routes do not name it shapes that body to a
// contract that door never declared.
//
// This case reads the table against the list of patterns and nothing more: it says that each
// route named is a door of this daemon, and it would pass a door that wrote any id at all.
// What a door writes is held by the census below, which reads the pairs the writes themselves
// made (routeAnswerProblems). The operator's compaction door
// (`POST /legion/v1/operator/claims/{token}/compact`) wrote AnswerCompact, whose one route is
// the controller's door, and the census is what names that.
//
// The patterns come from the server's routes() table, so a route held to them is held to a route
// this daemon answers.
func TestEveryRouteOfTheAnswerTableIsARegisteredRoute(t *testing.T) {
	patterns := registeredPatterns(t)
	registered := make(map[string]bool, len(patterns))
	for _, pattern := range patterns {
		registered[pattern] = true
	}

	for _, answer := range Answers() {
		for _, route := range answer.Routes {
			if !registered[route] {
				t.Errorf("the %s answer names the route %q, which NewServer registers no pattern for", answer.ID, route)
			}
		}
	}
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

// Every answer of this daemon states the contract it was written at, whatever the route and
// whatever the answer: the wrapper sets the header before the mux chooses a route, so a success,
// a refusal, the catch-all's 404 and a known path asked with the wrong method all carry it.
func TestEveryAnswerStatesTheDaemonsContract(t *testing.T) {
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

// The four routes that answer 204 write no body at all, so no writer of a body could put the
// header on them; the wrapper does. This drives one of the four to a real 204 over the whole
// server, rather than holding the shape of the handler.
func TestAnAnswerWithNoBodyStatesTheDaemonsContract(t *testing.T) {
	h := newHarness(t)
	_, boot := h.launch("LEGION-208", claim.RoleImplementer)
	session := "ses_implementer"
	registered := h.registerContract(boot, session, DaemonAPIVersion(), true)

	recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: registered.ClaimToken, SessionID: session, Secret: registered.Secret, Generation: registered.Generation,
	}, nil)

	if recorder.Code != http.StatusNoContent {
		t.Fatalf("ready = %d, want 204; body %s", recorder.Code, recorder.Body)
	}
	if recorder.Body.Len() != 0 {
		t.Fatalf("ready answered the body %s, want none: this case is about an answer with no body", recorder.Body)
	}
	if got, want := recorder.Header().Get(daemonContractHeader), strconv.Itoa(DaemonAPIVersion()); got != want {
		t.Errorf("the 204 carries %s %q, want %q", daemonContractHeader, got, want)
	}
}
