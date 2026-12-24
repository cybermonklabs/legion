package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestEachProcessMuxPatternIsDeclaredByOneModule(t *testing.T) {
	t.Parallel()
	mux := &routing.RecordingMux{}
	mountDispatchHandlers(mux, http.NewServeMux(), metrics.New(), nil, nil, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil)
	if faults := routing.CompareMounts(mux.Mounts, routing.All(), routing.ProcessMux); len(faults) != 0 {
		t.Fatalf("process mount faults: %q", faults)
	}
}

func TestMountedPathsExportsRepresentativeRoutes(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := runSubcommand(t.Context(), []string{"mounted-paths"}, envGetter(nil), &stdout, &stderr); code != 0 {
		t.Fatalf("envoy-dispatch mounted-paths: exit %d, stderr %q", code, stderr.String())
	}
	var output struct {
		Paths []struct {
			Package string  `json:"package"`
			Mux     string  `json:"mux"`
			Method  *string `json:"method"`
			Pattern string  `json:"pattern"`
			Serves  string  `json:"serves"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
		t.Fatalf("decode mounted-paths output: %v", err)
	}
	type pathKey struct{ pkg, mux, method, pattern string }
	want := map[pathKey]bool{
		{"cmd/dispatch", "process", "GET", "/livez"}:                   false,
		{"cmd/dispatch", "process", "GET", "/metrics"}:                 false,
		{"internal/dispatch/routes", "router", "POST", "/auth/logout"}: false,
		{"internal/dispatch/api", "router", "GET", "/ws/doc/{room}"}:   false,
	}
	for _, row := range output.Paths {
		if row.Method == nil {
			continue
		}
		key := pathKey{row.Package, row.Mux, *row.Method, row.Pattern}
		if seen, sample := want[key]; sample {
			if seen || strings.TrimSpace(row.Serves) == "" {
				t.Errorf("path %s lacks one described entry: %+v", row.Pattern, row)
			}
			want[key] = true
		}
	}
	for key, seen := range want {
		if !seen {
			t.Errorf("mounted paths are missing %+v", key)
		}
	}
	router := http.NotFoundHandler()
	handler := dispatchHandler(router, metrics.New(), nil, nil, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodHead, "/livez", nil))
	if response.Code != http.StatusNoContent {
		t.Errorf("HEAD /livez = %d, want %d", response.Code, http.StatusNoContent)
	}
}

func TestMountedPathsRefusesAnArgument(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := runSubcommand(t.Context(), []string{"mounted-paths", "extra"}, envGetter(nil), &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), `"extra"`) {
		t.Fatalf("envoy-dispatch mounted-paths extra: exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}
