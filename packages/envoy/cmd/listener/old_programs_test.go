package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/listener/startup"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAProgramTooOldToReceiveMessagesIsToldWhatToInstallWhateverTheListenersState(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	var logs logtest.Buffer
	logger := logging.NewWithWriter("test-machine", &logs)
	gate := startup.NewGate("v1", logger)
	handler := v1API(callers.Auth{Token: listenerTestToken, Logger: logger}, gate, newOldPrograms(met, logger))
	ask := func(method, path, bearer string) (int, listenerwire.APIError) {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(`{"session_id":"ses_old_program","topics":[]}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("User-Agent", "old-program/1")
		if bearer != "" {
			request.Header.Set("Authorization", "Bearer "+bearer)
		}
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		var body listenerwire.APIError
		if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s %s answered %d %q, want a JSON error: %v", method, path, answer.Code, answer.Body.String(), err)
		}
		return answer.Code, body
	}
	refused := 0
	wantTold := func(state, bearer string) {
		t.Helper()
		before := logs.Len()
		code, body := ask(http.MethodPost, "/v1/interests/subscribe", bearer)
		refused++
		if code != http.StatusConflict || body.Code != refusal.PathTooOld.String() || !strings.Contains(body.Error, nativeRelease) {
			t.Fatalf("an old program's registration at a listener %s = %d %+v, want 409 %s naming the release %s", state, code, body, refusal.PathTooOld, nativeRelease)
		}
		lines := parttest.Lines(logs.String()[before:], "listener: refused the registration of a program too old to receive messages",
			map[string]any{"level": "WARN", "user_agent": "old-program/1"})
		if len(lines) != 1 || strings.Contains(logs.String(), listenerTestToken) {
			t.Fatalf("the refusal logged %s, want one WARN line with the program's User-Agent and no credential", logs.String()[before:])
		}
	}

	wantTold("still starting, with no credential", "")
	if code, body := ask(http.MethodPost, "/v1/messages/send", listenerTestToken); code != http.StatusServiceUnavailable || body.Code != listenerwire.CodeServiceStarting {
		t.Fatalf("control: another route of a starting listener = %d %+v, want 503 %s", code, body, listenerwire.CodeServiceStarting)
	}

	routes := http.NewServeMux()
	registerV1Routes(routes, &listenerDeps{}, logger)
	gate.Open(routes)
	wantTold("that serves, with a wrong credential", "a-retired-token")
	wantTold("that serves, with the right credential", listenerTestToken)
	if code, body := ask(http.MethodPost, "/v1/legion/agents", ""); code != http.StatusUnauthorized {
		t.Fatalf("control: another route with no credential = %d %+v, want 401", code, body)
	}
	for _, gone := range []struct{ method, path string }{
		{http.MethodGet, "/v1/interests/subscribe"},
		{http.MethodPost, "/v1/interests/unsubscribe"},
		{http.MethodGet, "/v1/interests/ses_old_program"},
		{http.MethodGet, "/v1/legion/agents/sessions/ses_old_program"},
		{http.MethodGet, "/v1/legion/agents?issue=INFRA-448"},
		{http.MethodDelete, "/v1/legion/agents/sessions/ses_old_program"},
	} {
		if code, body := ask(gone.method, gone.path, listenerTestToken); code != http.StatusNotFound || body.Error != "not found" {
			t.Errorf("%s %s = %d %+v, want 404: the listener serves no such route", gone.method, gone.path, code, body)
		}
	}

	scrape := httptest.NewRecorder()
	met.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if want := oldProgramsMetric + " 3\n"; refused != 3 || !strings.Contains(scrape.Body.String(), want) {
		t.Fatalf("after %d refused registrations /metrics does not say %q:\n%s", refused, want, scrape.Body.String())
	}
}
