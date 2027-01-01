//go:build testhooks

package apitest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

const (
	TourExclusionProject = "TOURROSTER"
	TourExclusionService = "roster-reader"
	InterruptTestSession = "6aa5f170-2fe7-4444-a65a-01da43530be1"
	TourPrincipalLogin   = "verified-alice"
)

const RunReportSubmissionPattern = "/issues/{key}/runs/{run}/reports"

var TourPrincipal = auth.Principal{Issuer: "https://issuer.tour.example", Subject: "tour-subject-alice"}

var RouteTourTestHooks bool

const TourAccessAccount = "system:serviceaccount:agent-secrets:broker"

const TourContentWriteInstructions = "Shorten the route probe question."

type TourIssue struct {
	Key      string `json:"key"`
	Document string `json:"primary_artifact_id"`
}

const TourSourceMap = "index-tour.js.map"

const TourSession = "session-tour-0123456789"

const TourRecipient = "session-tour-recipient"

type TourGitHub struct {
	Mu      sync.Mutex
	Answers map[string]http.HandlerFunc
	reject  func(*http.Request)
}

func (g *TourGitHub) Answer(method, path string, handler http.HandlerFunc) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	g.Answers[method+" "+path] = handler
}

// AnswerQueries sets the answer to each GraphQL query about repository, an owner/name. The comparison of two
// commits asks this fake again once every step has run, so no step's answer takes the place of another's.
func (g *TourGitHub) AnswerQueries(repository string, handler http.HandlerFunc) {
	g.Answer(http.MethodPost, graphQLPath+" "+repository, handler)
}

const graphQLPath = "/graphql"

func (g *TourGitHub) RejectRequests(t testing.TB) {
	t.Helper()
	g.Mu.Lock()
	defer g.Mu.Unlock()
	g.reject = func(r *http.Request) { t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path) }
}

func (g *TourGitHub) Serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path == graphQLPath {
		var query struct {
			Variables struct {
				Owner string `json:"owner"`
				Name  string `json:"name"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		path += " " + query.Variables.Owner + "/" + query.Variables.Name
	}
	g.Mu.Lock()
	handler, ok := g.Answers[r.Method+" "+path]
	reject := g.reject
	g.Mu.Unlock()
	if reject != nil {
		reject(r)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		return
	}
	handler(w, r)
}

const TourInstallation = 77

type TourSecretsBroker struct {
	Server  *httptest.Server
	Mu      sync.Mutex
	Answers map[string]tourBrokerAnswer
	calls   map[string]int
	Note    func(state sidebyside.State)
}

type tourBrokerAnswer struct {
	Status int
	Body   string
}

func NewTourSecretsBroker(t *testing.T) *TourSecretsBroker {
	t.Helper()
	broker := &TourSecretsBroker{Answers: map[string]tourBrokerAnswer{}, calls: map[string]int{}}
	broker.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		broker.Mu.Lock()
		broker.calls[route]++
		answer, ok := broker.Answers[route]
		broker.Mu.Unlock()
		if !ok {
			answer = tourBrokerAnswer{Status: http.StatusOK, Body: `{"ok":true}`}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer.Status)
		_, _ = io.WriteString(w, answer.Body)
	}))
	testcleanup.Add(t, broker.Server.Close)
	return broker
}

func (b *TourSecretsBroker) Answer(method, path string, status int, body any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	set := sidebyside.SecretAnswer{Method: method, Path: path, Status: status, Body: string(encoded)}
	if b.Note != nil {
		b.Note(sidebyside.State{Secret: &set})
	}
	b.Put(set)
}

func (b *TourSecretsBroker) Put(set sidebyside.SecretAnswer) {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	b.Answers[set.Method+" "+set.Path] = tourBrokerAnswer{Status: set.Status, Body: set.Body}
}

func (b *TourSecretsBroker) CallsTo(method, path string) int {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	return b.calls[method+" "+path]
}

const PlannerSessionID = "01a0e090-4848-7473-acc5-fc96e6a646d3"
