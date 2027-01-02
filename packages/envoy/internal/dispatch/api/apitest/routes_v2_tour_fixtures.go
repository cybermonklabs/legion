//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	TourExclusionProject = "TOURROSTER"
	TourExclusionService = "roster-reader"
	// TourInternalExclusionProject is the project whose roster the tour reads under /api/internal.
	TourInternalExclusionProject = "TOURROSTERB"
	InterruptTestSession         = "6aa5f170-2fe7-4444-a65a-01da43530be1"
	TourPrincipalLogin           = "verified-alice"
)

const RunReportSubmissionPattern = "/issues/{key}/runs/{run}/reports"

type TourStopSource struct {
	*agentstream.Memory
	mu sync.Mutex
}

func (source *TourStopSource) Interrupt(send, reply context.Context, session, turn, writer string) (agentstream.Frame, error) {
	source.mu.Lock()
	defer source.mu.Unlock()
	frame, err := source.Memory.Interrupt(send, reply, session, turn, writer)
	if answer, valid := agentstream.ParseInterruptAnswer(frame); err == nil && valid && answer.Outcome == agentstream.Stopped {
		source.SetInterrupt(session, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	}
	return frame, err
}

var TourPrincipal = auth.Principal{Issuer: "https://issuer.tour.example", Subject: "tour-subject-alice"}

var RouteTourTestHooks bool

const TourAccessAccount = "system:serviceaccount:agent-secrets:broker"

const TourContentWriteInstructions = "Shorten the route probe question."

const TourOAuthClient = "Iv1.tour"

type TourIssue struct {
	Key      string `json:"key"`
	Document string `json:"primary_artifact_id"`
}

const TourSession = "session-tour-0123456789"

const TourRecipient = "session-tour-recipient"

type TourGitHub struct {
	Mu           sync.Mutex
	Answers      map[string]http.HandlerFunc
	repositories map[string]http.Handler
	reject       func(*http.Request)
	written      int
}

func (g *TourGitHub) Counted(serve http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.URL.Path != "/graphql" && !strings.HasSuffix(r.URL.Path, "/access_tokens") {
			g.Mu.Lock()
			g.written++
			g.Mu.Unlock()
		}
		serve(w, r)
	}
}

func (g *TourGitHub) Writes() int {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	return g.written
}

func (g *TourGitHub) Answer(method, path string, handler http.HandlerFunc) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	g.Answers[method+" "+path] = handler
}

func (g *TourGitHub) AnswerRepository(repo string, handler http.Handler) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	if g.repositories == nil {
		g.repositories = map[string]http.Handler{}
	}
	g.repositories[repo] = handler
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
	if parts := strings.SplitN(r.URL.Path, "/", 5); !ok && len(parts) > 3 && parts[1] == "repos" {
		var repository http.Handler
		if repository, ok = g.repositories[parts[2]+"/"+parts[3]]; ok {
			handler = repository.ServeHTTP
		}
	}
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
	Server      *httptest.Server
	Mu          sync.Mutex
	Answers     map[string]tourBrokerAnswer
	calls       map[string]int
	effects     map[string]TourBrokerEffect
	stateful    bool
	interrupt   bool
	interrupted string
	Note        func(state sidebyside.State)
}

type TourBrokerEffect struct {
	State       string   `json:"state"`
	Approver    string   `json:"approver"`
	Scopes      []string `json:"scopes"`
	Credentials int      `json:"credentials"`
	Events      int      `json:"events"`
}

func tourBrokerMutation(method, path string) bool {
	if method != http.MethodPost {
		return false
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 4 || parts[0] != "v1" {
		return false
	}
	switch parts[1] {
	case "credential-requests":
		return parts[3] == "approve" || parts[3] == "deny" || parts[3] == "dismiss"
	case "grants", "launcher-credentials":
		return parts[3] == "revoke-by-approver"
	case "person-signins":
		return parts[3] == "revoke"
	default:
		return false
	}
}

type tourBrokerAnswer struct {
	Status int
	Body   string
}

func NewTourSecretsBroker(t *testing.T) *TourSecretsBroker {
	t.Helper()
	broker := &TourSecretsBroker{Answers: map[string]tourBrokerAnswer{}, calls: map[string]int{}, effects: map[string]TourBrokerEffect{}}
	broker.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		broker.Mu.Lock()
		broker.calls[route]++
		answer, ok := broker.Answers[route]
		if !ok {
			answer = tourBrokerAnswer{Status: http.StatusOK, Body: `{"ok":true}`}
		}
		interrupt := false
		if broker.stateful && tourBrokerMutation(r.Method, r.URL.Path) && answer.Status >= 200 && answer.Status < 300 {
			effectKey := route
			if strings.HasSuffix(r.URL.Path, "/approve") || strings.HasSuffix(r.URL.Path, "/deny") {
				effectKey = http.MethodPost + " " + r.URL.Path[:strings.LastIndex(r.URL.Path, "/")] + "/decision"
			}
			prior, changed := broker.effects[effectKey]
			if !changed {
				var input struct {
					Approver string   `json:"approver"`
					Person   string   `json:"person"`
					Scopes   []string `json:"scopes"`
				}
				if err := json.Unmarshal(body, &input); err != nil {
					answer = tourBrokerAnswer{Status: http.StatusBadRequest, Body: `{"code":"INVALID_DECISION","error":"request body must be a JSON object"}`}
				} else {
					state := "revoked"
					switch {
					case strings.HasSuffix(r.URL.Path, "/approve"):
						state = "approved"
					case strings.HasSuffix(r.URL.Path, "/deny"):
						state = "denied"
					case strings.HasSuffix(r.URL.Path, "/dismiss"):
						state = "dismissed"
					}
					credentials := 0
					if state == "approved" {
						credentials = 1
					}
					approver := input.Approver
					if approver == "" {
						approver = input.Person
					}
					broker.effects[effectKey] = TourBrokerEffect{
						State: state, Approver: approver, Scopes: input.Scopes,
						Credentials: prior.Credentials + credentials, Events: prior.Events + 1,
					}
					broker.updateLookup(r.URL.Path, state)
					if broker.interrupt {
						broker.interrupt, interrupt, broker.interrupted = false, true, route
					}
				}
			} else if prior.State == "approved" || prior.State == "denied" {
				answer = tourBrokerAnswer{Status: http.StatusConflict, Body: `{"code":"RECORD_TERMINAL","error":"this machine login has already been decided"}`}
			}
		}
		broker.Mu.Unlock()
		if interrupt {
			panic(http.ErrAbortHandler)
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

func (b *TourSecretsBroker) Writes() int {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	written := 0
	for _, effect := range b.effects {
		written += effect.Events
	}
	return written
}

func (b *TourSecretsBroker) updateLookup(path, state string) {
	if state != "approved" && state != "denied" {
		return
	}
	key := http.MethodPost + " /v1/machine-logins/lookup"
	answer, ok := b.Answers[key]
	if !ok {
		return
	}
	var record map[string]any
	if json.Unmarshal([]byte(answer.Body), &record) != nil || record["record_id"] != strings.Split(path, "/")[3] {
		return
	}
	record["state"] = state
	record["decided"] = map[string]any{"event": state, "at": time.Now().UTC(), "credential_id": nil}
	if state == "approved" {
		record["decided"].(map[string]any)["credential_id"] = "tour-credential"
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		panic(err)
	}
	answer.Body = string(encoded)
	b.Answers[key] = answer
}

func (b *TourSecretsBroker) UseState() {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	b.stateful = true
}

func (b *TourSecretsBroker) FailAfterChange() {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	b.stateful, b.interrupt, b.interrupted = true, true, ""
}

func (b *TourSecretsBroker) InterruptedRoute() string {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	return b.interrupted
}

func (b *TourSecretsBroker) Changed() map[string]TourBrokerEffect {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	found := make(map[string]TourBrokerEffect, len(b.effects))
	for route, effect := range b.effects {
		effect.Scopes = append([]string(nil), effect.Scopes...)
		found[route] = effect
	}
	return found
}

const PlannerSessionID = "01a0e090-4848-7473-acc5-fc96e6a646d3"
