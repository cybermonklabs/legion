//go:build testhooks

package apitest

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/testcleanup"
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

func (g *TourGitHub) RejectRequests(t testing.TB) {
	t.Helper()
	g.Mu.Lock()
	defer g.Mu.Unlock()
	g.reject = func(r *http.Request) { t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path) }
}

func (g *TourGitHub) Serve(w http.ResponseWriter, r *http.Request) {
	g.Mu.Lock()
	handler, ok := g.Answers[r.Method+" "+r.URL.Path]
	reject := g.reject
	g.Mu.Unlock()
	if reject != nil {
		reject(r)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if !ok {
		if RespondCodegraphTourRepository(w, r) {
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		return
	}
	handler(w, r)
}

const CodegraphTourProject = "CGTOUR"

const codegraphTourInstallation = 78

func CodegraphTourRepositoryID(fullName string) int64 {
	raw, ok := strings.CutPrefix(fullName, "example/codegraph-")
	if !ok {
		return 0
	}
	id, err := uuid.Parse(raw)
	if err != nil || id.String() != raw {
		return 0
	}
	return int64(binary.BigEndian.Uint64(id[:8])&(1<<52-1)) + 1
}

func RespondCodegraphTourRepository(w http.ResponseWriter, r *http.Request) bool {
	installationPath := "/app/installations/" + strconv.Itoa(codegraphTourInstallation)
	grant := map[string]string{"contents": "read", "metadata": "read"}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == installationPath:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": codegraphTourInstallation, "permissions": grant})
		return true
	case r.Method == http.MethodPost && r.URL.Path == installationPath+"/access_tokens":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_codegraph_tour", "expires_at": time.Now().Add(time.Hour).UTC(), "permissions": grant})
		return true
	}
	fullName, repoPath := strings.CutPrefix(r.URL.Path, "/repos/")
	fullName, installation := strings.CutSuffix(fullName, "/installation")
	id := CodegraphTourRepositoryID(fullName)
	if !repoPath || r.Method != http.MethodGet || id == 0 {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	if installation {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": codegraphTourInstallation, "permissions": grant})
		return true
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "full_name": fullName, "default_branch": "main"})
	return true
}

const TourInstallation = 77

type TourSecretsBroker struct {
	Server  *httptest.Server
	Mu      sync.Mutex
	Answers map[string]tourBrokerAnswer
	calls   map[string]int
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
	b.Mu.Lock()
	defer b.Mu.Unlock()
	b.Answers[method+" "+path] = tourBrokerAnswer{Status: status, Body: string(encoded)}
}

func (b *TourSecretsBroker) CallsTo(method, path string) int {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	return b.calls[method+" "+path]
}

const PlannerSessionID = "01a0e090-4848-7473-acc5-fc96e6a646d3"
