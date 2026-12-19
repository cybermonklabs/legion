package accesslog

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The request line is the one the log sink of Dispatch's requests selects, by severity INFO and
// the message, and reads by its members. One served request, under the handler Dispatch logs
// through (logging.NewCloudHandler), writes one JSON object with severity INFO, message
// Message, method, route, path and user_agent as strings, and status, elapsed_ms and bytes as
// JSON numbers.
func TestTheRequestLineIsTheFormTheSinkReads(t *testing.T) {
	logged := &lockedBuffer{}
	logtest.SetDefault(t, logging.NewCloudHandler(logged))
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/T-1", nil)
	request.Header.Set("User-Agent", "dispatch-cli/1.0")
	Handler("/api/v1/issues/{key}", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "served")
	})).ServeHTTP(httptest.NewRecorder(), request)

	written := logged.String()
	lines := logtest.CloudLines(t, written)
	if len(lines) != 1 {
		t.Fatalf("want one line, the request's, got:\n%s", written)
	}
	entry := lines[0]
	for key, want := range map[string]string{
		"severity":   "INFO",
		"message":    Message,
		"method":     http.MethodGet,
		"route":      "/api/v1/issues/{key}",
		"path":       "/api/v1/issues/T-1",
		"user_agent": "dispatch-cli/1.0",
	} {
		if value := entry[key]; value.Kind() != '"' || logtest.MemberText(value) != want {
			t.Errorf("%s = %s, want the string %q: %s", key, value, want, written)
		}
	}
	for key, want := range map[string]string{"status": "200", "bytes": "6", "elapsed_ms": ""} {
		value := entry[key]
		if value.Kind() != '0' {
			t.Errorf("%s = %s, want a JSON number: %s", key, value, written)
		} else if want != "" && value.String() != want {
			t.Errorf("%s = %s, want %s: %s", key, value, want, written)
		}
	}
}
