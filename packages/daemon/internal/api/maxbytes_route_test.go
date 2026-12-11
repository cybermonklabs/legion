package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/metrics"
)

func TestOversizedBodyClosesOnlyItsConnection(t *testing.T) {
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Routes: []string{"POST /"}})
	s := &server{metrics: r}
	handler := s.measured("POST /", func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/nested" {
			w = &completionAnswer{ResponseWriter: w}
		}
		var value map[string]any
		if _, err := decodeJSON(w, req, &value, true); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewServer(http.HandlerFunc(handler))
	defer server.Close()
	for _, tc := range []struct {
		name, path string
		size       int
		wantClose  bool
	}{
		{"within", "/", maxRequestBytes, false},
		{"oversize", "/", maxRequestBytes + 1, true},
		{"nested within", "/nested", maxRequestBytes, false},
		{"nested oversize", "/nested", maxRequestBytes + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, err := server.Client().Post(server.URL+tc.path, "application/json", strings.NewReader(strings.Repeat("x", tc.size)))
			if err != nil {
				t.Fatal(err)
			}
			if err := response.Body.Close(); err != nil {
				t.Fatal(err)
			}
			if response.Close != tc.wantClose {
				t.Fatalf("Close = %t, want %t", response.Close, tc.wantClose)
			}
		})
	}
}
