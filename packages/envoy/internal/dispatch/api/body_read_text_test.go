package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type bodyCutMidway struct {
	started bool
	cause   string
}

func (b *bodyCutMidway) Read(p []byte) (int, error) {
	if !b.started {
		b.started = true
		return copy(p, `{"markdown":`), nil
	}
	return 0, errors.New(b.cause)
}

// A body whose read fails partway is refused 400 REQUEST_BODY_UNREADABLE. A route in the problem
// form answers it in fixed words, as a problem, and names nothing of the failed read in the answer
// or in the API's log, which records the code, the operation and the error's fields. An /api/v1
// route keeps the words it answers on main, the read's own error among them, until the last part.
//
//nolint:paralleltest // it swaps the default logger (captureServerLog, logtest.SetDefault).
func TestAProblemFormRouteRefusesAnUnreadableBodyInFixedWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfAFailedBodyRead"
	logged := captureServerLog(t)
	mux := http.NewServeMux()
	served := register(mux, t.Context(), Deps{AgentTokens: sharedAgentTokens(t, "agent-token")})
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })

	request := httptest.NewRequest(http.MethodPost, "/api/v2/markdown-round-trips",
		&bodyCutMidway{cause: "read tcp 10.0.0.7:443->10.0.0.9:51234: connection reset by peer " + canary})
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)

	var problem struct {
		Code   string `json:"code"`
		Error  string `json:"error"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &problem); err != nil {
		t.Fatalf("the refusal %s is no JSON: %v", response.Body.String(), err)
	}
	if response.Code != http.StatusBadRequest || problem.Code != apicode.RequestBodyUnreadable.Name() ||
		response.Header().Get("Content-Type") != apirefusal.ProblemContentType {
		t.Fatalf("answered %d %s under %q, want 400 REQUEST_BODY_UNREADABLE as a problem",
			response.Code, response.Body.String(), response.Header().Get("Content-Type"))
	}
	if problem.Error != "could not read the request body" || problem.Detail != problem.Error {
		t.Errorf("the refusal reads %q (detail %q), want the fixed words could not read the request body", problem.Error, problem.Detail)
	}
	logs := logged.String()
	for _, leaked := range []string{canary, "10.0.0.7", "10.0.0.9", "connection reset"} {
		if strings.Contains(response.Body.String(), leaked) {
			t.Errorf("the refusal names %q of the failed read: %s", leaked, response.Body.String())
		}
		if strings.Contains(logs, leaked) {
			t.Errorf("the API's log names %q of the failed read: %s", leaked, logs)
		}
	}
	for _, field := range []string{"code=" + apicode.RequestBodyUnreadable.Name(), `operation="POST /api/v2/markdown-round-trips"`} {
		if !strings.Contains(logs, field) {
			t.Errorf("the API's log lacks %s: %s", field, logs)
		}
	}
}
