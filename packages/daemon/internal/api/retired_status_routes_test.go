package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// Each route that wrote a status for its caller refuses an older plugin's call, whatever its body,
// with what to do in Dispatch instead, and writes nothing.
func TestTheRoutesThatWroteAStatusRefuseWithTheDispatchWrite(t *testing.T) {
	t.Parallel()
	statuses := &statusRecorder{}
	handler := NewServer("127.0.0.1", 0, Options{Dispatch: statuses}).Handler
	post := func(path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(w, r)
		return w
	}

	refused(t, post("/legion/v1/issues/pod-update", `{}`), http.StatusBadRequest, "MISSING_FIELD")
	for path, body := range map[string]string{
		"/legion/v1/issues/status":  `{"grantId":"g","issue":"LEGION-209","status":"todo","expectedSequence":4}`,
		"/legion/v1/waves/release":  `{"grantId":"g","issues":["LEGION-209"]}`,
		"/legion/v1/children/rerun": `{"grantId":"g","issue":"LEGION-209"}`,
		"/legion/v1/children/park":  `{"grantId":"g","issue":"LEGION-209"}`,
	} {
		t.Run(path, func(t *testing.T) {
			if reason := refused(t, post(path, body), http.StatusGone, "ROUTE_REMOVED"); !strings.Contains(reason, record.ChildStatusRule) {
				t.Fatalf("POST %s refused with %q, which does not say how to write the status in Dispatch", path, reason)
			}
		})
	}
	if len(statuses.writes) != 0 {
		t.Fatalf("the refused calls wrote to Dispatch: %+v", statuses.writes)
	}
}
