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
	start   string
	started bool
	cause   string
}

func (b *bodyCutMidway) Read(p []byte) (int, error) {
	if !b.started {
		b.started = true
		return copy(p, b.start), nil
	}
	return 0, errors.New(b.cause)
}

func holdUnreadableBody(t *testing.T, logged *logBuffer, handler http.Handler, request *http.Request, canary, operation string) {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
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
	for _, field := range []string{"code=" + apicode.RequestBodyUnreadable.Name(), `operation="` + operation + `"`} {
		if !strings.Contains(logs, field) {
			t.Errorf("the API's log lacks %s: %s", field, logs)
		}
	}
}

// A JSON body whose read fails partway is refused 400 REQUEST_BODY_UNREADABLE on a route in the
// problem form, in fixed words, as a problem. Neither the answer nor the API's log names the failed
// read's words, and the log records the code and the operation.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAProblemFormRouteRefusesAnUnreadableBodyInFixedWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfAFailedBodyRead"
	logged := captureDebugLog(t)
	mux := http.NewServeMux()
	served := register(mux, t.Context(), Deps{AgentTokens: sharedAgentTokens(t, "agent-token")})
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })

	request := httptest.NewRequest(http.MethodPost, "/api/v2/markdown-round-trips", &bodyCutMidway{
		start: `{"markdown":`, cause: "read tcp 10.0.0.7:443->10.0.0.9:51234: connection reset by peer " + canary,
	})
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	holdUnreadableBody(t, logged, mux, request, canary, "POST /api/v2/markdown-round-trips")
}

// A multipart upload whose body read fails partway is refused 400 REQUEST_BODY_UNREADABLE on a
// route in the problem form, in fixed words, as a problem, not as an invalid multipart body.
// Neither the answer nor the API's log names the failed read's words, and the log records the code
// and the operation.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAProblemFormUploadRefusesAnInterruptedMultipartBodyInFixedWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfAFailedUploadRead"
	logged := captureDebugLog(t)
	handler, _, _ := newTestServer(t, testServerOptions{})
	if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "UPLD", "name": "Uploads",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", created.Code, created.Body.String())
	}
	const boundary = "interrupted-upload"
	start := "--" + boundary + "\r\n" +
		"Content-Disposition: form-data; name=\"name\"\r\n\r\nnotes.md\r\n" +
		"--" + boundary + "\r\n" +
		"Content-Disposition: form-data; name=\"file\"; filename=\"notes.md\"\r\n" +
		"Content-Type: text/markdown\r\n\r\n# Notes\n"
	request := httptest.NewRequest(http.MethodPost, "/api/v2/projects/UPLD/artifacts", &bodyCutMidway{
		start: start, cause: "read tcp 10.0.0.7:443->10.0.0.9:51234: connection reset by peer " + canary,
	})
	request.Header = asUser("alice")
	request.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	holdUnreadableBody(t, logged, handler, request, canary, "POST /api/v2/projects/{key}/artifacts")
}
