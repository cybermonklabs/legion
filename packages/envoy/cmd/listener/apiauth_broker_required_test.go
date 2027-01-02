package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/listener/startup"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestALongTextOfACallerIsReadToABoundAlone(t *testing.T) {
	t.Parallel()
	const reads = 16 << 10
	token := "sk-ant-" + strings.Repeat("a", reads-100)
	long := token + " " + strings.Repeat("b", 1<<20)
	want := credentialform.Mark + " " + strings.Repeat("b", reads-len(token)-1)
	served := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	open := func(logger *logging.Logger) http.Handler { return callers.Admit(callers.Auth{Logger: logger}, served) }
	starting := func(logger *logging.Logger) http.Handler { return startup.NewGate("v1", logger) }
	for _, row := range []struct {
		message, field string
		handler        func(logger *logging.Logger) http.Handler
		sent           func(r *http.Request)
	}{
		{admittedWithNoCredential, "user_agent", open, func(r *http.Request) { r.Header.Set("User-Agent", long) }},
		{"listener: request for a host it does not serve", "host", open, func(r *http.Request) { r.Host = long }},
		{"listener: request for a host it does not serve", "path", open, func(r *http.Request) { r.Host, r.URL.Path = "other.example", long }},
		{"request refused while starting", "path", starting, func(r *http.Request) { r.URL.Path = long }},
		{"request refused while starting", "method", starting, func(r *http.Request) { r.Method = long }},
	} {
		var logged logtest.Buffer
		request := callerstest.BearerRequest("/v1/sessions", "")
		row.sent(request)
		row.handler(logging.NewWithWriter("test-machine", &logged)).ServeHTTP(httptest.NewRecorder(), request)
		var record map[string]any
		if err := json.Unmarshal([]byte(logged.String()), &record); err != nil {
			t.Fatalf("%s: the log is not one line of JSON: %.300q", row.message, logged.String())
		}
		if got, _ := record[row.field].(string); record["msg"] != row.message || got != want {
			t.Errorf("%q holds the field %s of a caller with %d of its %d bytes, want %d", record["msg"], row.field, len(got), len(long), len(want))
		}
	}
}
