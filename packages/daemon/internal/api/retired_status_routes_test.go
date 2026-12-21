package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRetiredStatusRoutesAreNotMounted(t *testing.T) {
	t.Parallel()
	handler := NewServer("127.0.0.1", 0, Options{}).Handler
	post := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		r.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(w, r)
		return w
	}

	live := post("/legion/v1/issues/pod-update")
	refused(t, live, http.StatusBadRequest, "MISSING_FIELD")
	for _, path := range []string{
		"/legion/v1/issues/status",
		"/legion/v1/waves/release",
		"/legion/v1/children/rerun",
		"/legion/v1/children/park",
	} {
		t.Run(path, func(t *testing.T) {
			if w := post(path); w.Code != http.StatusNotFound {
				t.Fatalf("POST %s: got %d %s, want 404", path, w.Code, w.Body)
			}
		})
	}
}
