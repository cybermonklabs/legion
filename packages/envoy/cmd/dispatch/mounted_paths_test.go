package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestMountedPathsExportsRepresentativeRoutes(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := runSubcommand(t.Context(), []string{"mounted-paths"}, envGetter(nil), &stdout, &stderr); code != 0 {
		t.Fatalf("envoy-dispatch mounted-paths: exit %d, stderr %q", code, stderr.String())
	}
	var output struct {
		Paths []routing.Row `json:"paths"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
		t.Fatalf("decode mounted-paths output: %v", err)
	}
	declared := routing.All()
	if len(declared) == 0 {
		t.Fatal("no package of the server mounts a path, so the export proves nothing")
	}
	if !slices.Equal(output.Paths, declared) {
		t.Errorf("mounted-paths printed %d rows, want the %d the packages mount:\n got %+v\nwant %+v",
			len(output.Paths), len(declared), output.Paths, declared)
	}
	muxes := map[string]bool{routing.ProcessMux: false, routing.RouterMux: false}
	seen := map[[3]string]bool{}
	for _, row := range output.Paths {
		key := [3]string{row.Mux, row.Method, row.Pattern}
		if seen[key] {
			t.Errorf("path %s has more than one entry on its mux and method: %+v", row.Pattern, row)
		}
		seen[key] = true
		if strings.TrimSpace(row.Serves) == "" || row.Package == "" {
			t.Errorf("path %s lacks a described entry: %+v", row.Pattern, row)
		}
		if _, known := muxes[row.Mux]; !known {
			t.Errorf("path %s is on mux %q, which serves nothing", row.Pattern, row.Mux)
		}
		muxes[row.Mux] = true
	}
	for mux, mounted := range muxes {
		if !mounted {
			t.Errorf("mounted paths name no path on the %s mux", mux)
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
