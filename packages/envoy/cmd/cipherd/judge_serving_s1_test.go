package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const servingJudgeIssueAnswer = `{"key":"EX-42","title":"Public fixture","status":"ready"}`

const (
	servingJudgeReadEnded     = "the held read ended"
	servingJudgeWindowPassed  = "the live window passed"
	servingJudgeRequestEnded  = "request context ended"
	servingJudgeFixtureAnswer = "fixture release"
)

type servingJudgeIssue struct {
	entered chan struct{}
	ended   chan struct{}
	release chan struct{}
	abandon chan struct{}

	mu          sync.Mutex
	request     context.Context
	enteredAt   time.Time
	endedAt     time.Time
	end         string
	wrote       bool
	writeErr    error
	released    bool
	abandoned   bool
	askServedAt time.Time
	unexpected  []string
}

type servingJudgeIssueState struct {
	end         string
	requestErr  error
	enteredAt   time.Time
	endedAt     time.Time
	askServedAt time.Time
	wrote       bool
	writeErr    error
	released    bool
	abandoned   bool
	unexpected  []string
}

type servingJudgeStatus struct {
	resource string
	status   int
}

func newServingJudgeIssue() *servingJudgeIssue {
	return &servingJudgeIssue{entered: make(chan struct{}), ended: make(chan struct{}), release: make(chan struct{}), abandon: make(chan struct{})}
}

func (h *servingJudgeIssue) take(r *http.Request) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.request != nil {
		return false
	}
	h.request, h.enteredAt = r.Context(), time.Now()
	close(h.entered)
	return true
}

func (h *servingJudgeIssue) hold(w http.ResponseWriter, r *http.Request) {
	end, wrote := servingJudgeRequestEnded, false
	var writeErr error
	select {
	case <-r.Context().Done():
	case <-h.abandon:
		end = "fixture cleanup"
	case <-h.release:
		if r.Context().Err() == nil {
			end, wrote = servingJudgeFixtureAnswer, true
			_, writeErr = w.Write([]byte(servingJudgeIssueAnswer))
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.end, h.endedAt, h.wrote, h.writeErr = end, time.Now(), wrote, writeErr
	close(h.ended)
}

func (h *servingJudgeIssue) releaseLive() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.request == nil || h.request.Err() != nil || h.end != "" || h.released || h.abandoned {
		return false
	}
	h.released = true
	close(h.release)
	return true
}

func (h *servingJudgeIssue) abandonHeld() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.abandoned = true
	close(h.abandon)
}

func (h *servingJudgeIssue) refuse(w http.ResponseWriter, status int, why string) {
	h.mu.Lock()
	h.unexpected = append(h.unexpected, why)
	h.mu.Unlock()
	w.WriteHeader(status)
}

func (h *servingJudgeIssue) answeredAsk(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		h.unexpected = append(h.unexpected, "the judge ask answer was not written")
		return
	}
	h.askServedAt = time.Now()
}

func (h *servingJudgeIssue) state() servingJudgeIssueState {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := servingJudgeIssueState{end: h.end, enteredAt: h.enteredAt, endedAt: h.endedAt, askServedAt: h.askServedAt, wrote: h.wrote, writeErr: h.writeErr, released: h.released, abandoned: h.abandoned, unexpected: slices.Clone(h.unexpected)}
	if h.request != nil {
		state.requestErr = h.request.Err()
	}
	return state
}

func observeServingJudgeIssue(t *testing.T, held *servingJudgeIssue, exited <-chan struct{}) (string, time.Time) {
	t.Helper()
	windowEnd := time.Now().Add(12 * time.Second)
	window := time.NewTimer(time.Until(windowEnd))
	defer window.Stop()
	var expired <-chan time.Time
	if end, bounded := testwait.GiveUpAt(t); bounded {
		giveUp := time.NewTimer(time.Until(end))
		defer giveUp.Stop()
		expired = giveUp.C
	}
	select {
	case <-held.ended:
		return servingJudgeReadEnded, windowEnd
	case <-exited:
		return "the serving broker exited", windowEnd
	case <-window.C:
		return servingJudgeWindowPassed, windowEnd
	case <-expired:
		return "the test's give-up passed", windowEnd
	case <-t.Context().Done():
		return "the test context ended", windowEnd
	}
}

func requireServingJudgeBudget(t *testing.T, step string) {
	t.Helper()
	if err := t.Context().Err(); err != nil {
		t.Fatalf("%s: the test context ended: %v", step, err)
	}
	if end, bounded := testwait.GiveUpAt(t); bounded && !time.Now().Before(end) {
		t.Fatalf("%s: the test's give-up passed", step)
	}
}

func requireServingJudgeWarnings(t *testing.T, broker *brokerProcess, timedOut bool) {
	t.Helper()
	log := broker.Log()
	if len(recordsWith(log, judgeDispatchCheckCommand+": startup check stopped unexpectedly", nil)) != 0 {
		t.Fatal("the serving judge's startup check stopped unexpectedly")
	}
	warnings := recordsWith(log, judgeDispatchCheckCommand, map[string]any{"severity": "WARNING"})
	switch {
	case !timedOut && len(warnings) != 0:
		t.Fatalf("the live serving judge check warned %d times; want no warning", len(warnings))
	case timedOut && len(warnings) != 1:
		t.Fatalf("the ended serving judge check warned %d times; want only its issue read's failure", len(warnings))
	case timedOut:
		text, _ := warnings[0]["error"].(string)
		ranOut := strings.Contains(text, "Client.Timeout") || strings.HasSuffix(text, "context deadline exceeded")
		if !strings.HasPrefix(text, "the issue or spec read failed: ") || !ranOut {
			t.Fatalf("the serving judge's issue warning does not say that its HTTP client's time ran out: %q; want Client.Timeout, or the context's deadline, which net/http sets to the same moment", text)
		}
	}
}

func TestTheServingJudgeClientTakesTheAdmittedGiveUpInPlaceOfItsTenSecondGuard(t *testing.T) {
	t.Parallel()
	timedOut := false
	cleaned := t.Run("serving broker", func(t *testing.T) {
		timedOut = runServingJudgeIssue(t)
	})
	if cleaned && timedOut {
		requireServingJudgeBudget(t, "after owned-resource cleanup")
		t.Fatal("Client.Timeout ended the held judge issue read before fixture release. The read must stay live for 12s and until fixture release.")
	}
}

func runServingJudgeIssue(t *testing.T) bool {
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s is unset: this witness serves its broker from its own target's PostgreSQL and takes no skip", storetest.DatabaseURLEnv)
	}
	const (
		account  = "system:serviceaccount:example:judge"
		audience = "judge-check-exchange"
		issue    = "EX-42"
		ask      = "0ca0c519-0940-43a0-8d2d-ea8e99a2a34a"
		access   = "fixture-access-token"
	)
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "judge-check")
	projected := mintPodToken(t, issuer, signing, account, audience, "judge-pod")
	exchangeFile := filepath.Join(t.TempDir(), "exchange-token")
	if err := os.WriteFile(exchangeFile, []byte(projected), 0o600); err != nil {
		t.Fatal(err)
	}
	accessFile := filepath.Join(t.TempDir(), "access-token")
	if err := os.WriteFile(accessFile, []byte(access), 0o600); err != nil {
		t.Fatal(err)
	}
	held := newServingJudgeIssue()
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+access {
			if r.URL.Path == "/api/v2/projects/EX/membership" {
				_, _ = w.Write([]byte(`{"visible":true}`))
			} else {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":"UNAUTHORIZED"}`))
			}
			return
		}
		token, dpop := strings.CutPrefix(r.Header.Get("Authorization"), "DPoP ")
		if !dpop || token == "" || token == projected || token == access || r.Header.Get("DPoP") == "" {
			held.refuse(w, http.StatusUnauthorized, "a judge read without the broker's own DPoP credential")
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/issues/" + issue:
			if held.take(r) {
				held.hold(w, r)
				return
			}
			_, _ = w.Write([]byte(servingJudgeIssueAnswer))
		case "GET /api/v2/issues/" + issue + "/artifacts":
			_, _ = w.Write([]byte(`{"items":[{"slug":"spec","kind":"doc","markdown":"# Public spec"}],"total":1,"limit":50,"offset":0}`))
		case "GET /api/v2/asks/" + ask:
			_, err := w.Write([]byte(`{"id":"0ca0c519-0940-43a0-8d2d-ea8e99a2a34a","issue_key":"EX-42","state":"answered","question":"May the judge read this?","answer":{"user":"ada@example.com"}}`))
			held.answeredAsk(err)
		default:
			held.refuse(w, http.StatusNotFound, "a judge read of no fixture route")
		}
	}))
	t.Cleanup(dispatch.Close)
	t.Cleanup(held.abandonHeld)
	binary := buildBrokerWithTestTimeUnit(t)
	t.Logf("the serving broker runs %s with no subcommand and BROKER_TEST_GIVE_UP=none", binary)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: []string{
		"BROKER_DATABASE_URL=" + storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0", "BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory", "BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
		"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_EXCHANGE_K8S_AUDIENCE=" + audience,
		"BROKER_EXCHANGE_READ_ACCOUNTS=" + account + "=dispatch-judge=dispatch-judge",
		"BROKER_JUDGE_DISPATCH_URL=" + dispatch.URL,
		"BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE=" + exchangeFile,
		"BROKER_JUDGE_DISPATCH_CHECK=" + issue + "," + ask,
		"BROKER_PROJECT_ACCESS_URL=" + dispatch.URL,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE=" + accessFile,
		"BROKER_K8S_OIDC_AUDIENCE=judge-check-api",
		"BROKER_TEST_GIVE_UP=none",
	}})
	if got := broker.AwaitRecord(t, "model judge", nil)["state"]; got != "off" {
		t.Fatalf("model judge started with state %v", got)
	}
	requireHealthy(t, broker.Addr)
	testwait.Receive(t, "the serving broker's first authenticated judge issue read", held.entered)
	readyAt := time.Now()
	if state := held.state(); state.end != "" || state.requestErr != nil {
		t.Fatalf("the held judge issue ended by %q (%v) before serving readiness and its live window", state.end, state.requestErr)
	}
	requireServingJudgeBudget(t, "before the live window")
	outcome, windowEnd := observeServingJudgeIssue(t, held, broker.Exited)
	state := held.state()
	t.Logf("live window: %s; the held issue read entered %s and serving readiness completed %s", outcome, state.enteredAt.Format(time.RFC3339Nano), readyAt.Format(time.RFC3339Nano))
	if state.end != "" {
		t.Logf("the held issue read ended %s by %q, %s after it entered", state.endedAt.Format(time.RFC3339Nano), state.end, state.endedAt.Sub(state.enteredAt))
	}
	requireServingJudgeBudget(t, "after the live window")
	timedOut := false
	switch outcome {
	case servingJudgeReadEnded:
		if !state.endedAt.Before(windowEnd) {
			t.Fatal("the held judge issue ended after its 12s observation window, which classifies no early client end")
		}
		if state.end != servingJudgeRequestEnded || state.requestErr == nil || state.wrote || state.released || state.abandoned || !state.endedAt.After(readyAt) {
			t.Fatalf("the held judge issue ended by %q (request %v, answer written %t, released %t, abandoned %t) in its live window, which classifies no serving client end", state.end, state.requestErr, state.wrote, state.released, state.abandoned)
		}
		timedOut = true
	case servingJudgeWindowPassed:
		if !held.releaseLive() {
			state = held.state()
			t.Fatalf("the held judge issue ended by %q (%v) as its 12s live window passed, before fixture release", state.end, state.requestErr)
		}
		testwait.Receive(t, "the released judge issue handler to return", held.ended)
		if state = held.state(); state.end != servingJudgeFixtureAnswer || !state.wrote || state.writeErr != nil {
			t.Fatalf("the released judge issue ended by %q (write %v); want its answer written", state.end, state.writeErr)
		}
	default:
		t.Fatalf("the live window ended because %s, which classifies nothing", outcome)
	}
	select {
	case <-broker.Exited:
		t.Fatal("the serving broker exited before its post-observation health check")
	default:
	}
	requireHealthy(t, broker.Addr)
	judgeReads := []servingJudgeStatus{{"issue", 200}, {"spec", 200}, {"ask", 200}}
	if timedOut {
		judgeReads = []servingJudgeStatus{{"issue", 0}, {"ask", 200}}
	}
	for _, read := range judgeReads {
		broker.AwaitRecord(t, judgeDispatchCheckCommand, map[string]any{"credential": "judge", "resource": read.resource, "status": read.status})
	}
	if timedOut {
		broker.AwaitRecord(t, judgeDispatchCheckCommand, map[string]any{"severity": "WARNING"})
	}
	for _, read := range []servingJudgeStatus{{"issue", 401}, {"spec", 401}, {"ask", 401}, {"membership", 200}} {
		broker.AwaitRecord(t, judgeDispatchCheckCommand, map[string]any{"credential": "access-account", "resource": read.resource, "status": read.status})
	}
	state = held.state()
	if len(state.unexpected) != 0 || !state.askServedAt.After(state.enteredAt) {
		t.Fatalf("the Dispatch fixture refused %v, or answered no judge ask after the held issue read", state.unexpected)
	}
	if timedOut && (state.released || state.abandoned) {
		t.Fatal("the fixture released or abandoned the held judge issue before its end was classified")
	}
	requireServingJudgeBudget(t, "before cleanup")
	stopBroker(t, broker)
	dispatch.Close()
	requireServingJudgeWarnings(t, broker, timedOut)
	t.Logf("the serving broker stopped and the Dispatch fixture closed; the held issue read ended by %q", state.end)
	return timedOut
}
