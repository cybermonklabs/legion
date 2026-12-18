package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestTheProbesMountedAreTheDeclaredRows(t *testing.T) {
	t.Parallel()
	mux := &routing.RecordingMux{}
	mountDispatchHandlers(mux, http.NewServeMux(), metrics.New(), nil, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil, consumernames.ModeFixed)
	if faults := routing.CompareMounts(mux.Mounts, routing.All(), routing.ProcessMux); len(faults) != 0 {
		t.Fatalf("process mount faults: %q", faults)
	}
}

func TestMountedPathsPrintsEveryDeclaredPath(t *testing.T) {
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
	const (
		process = "cmd/dispatch"
		routes  = "internal/dispatch/routes"
		api     = "internal/dispatch/api"
	)
	want := []pathKey{
		{process, "process", "", "/"},
		{process, "process", "GET", "/healthz"},
		{process, "process", "GET", "/livez"},
		{process, "process", "GET", "/metrics"},
		{routes, "router", "", "/"},
		{routes, "router", "POST", "/api/csp-reports"},
		{routes, "router", "", "/api/github/rest/"},
		{routes, "router", "POST", "/api/v2/rum/forward"},
		{routes, "router", "GET", "/auth/_dev/signin"},
		{routes, "router", "GET", "/auth/callback"},
		{routes, "router", "GET", "/auth/github/callback"},
		{routes, "router", "GET", "/auth/github/complete"},
		{routes, "router", "POST", "/auth/github/complete"},
		{routes, "router", "POST", "/auth/github/start"},
		{routes, "router", "POST", "/auth/logout"},
		{routes, "router", "GET", "/auth/start"},
		{routes, "router", "GET", "/auth/whoami"},
		{api, "router", "GET", "/ws/doc/{room}"},
		{api, "router", "GET", "/ws/live"},
	}
	got := make([]pathKey, 0, len(output.Paths))
	for _, row := range output.Paths {
		if row.Method == nil || strings.TrimSpace(row.Serves) == "" {
			t.Fatalf("path %s on the %s mux must have a method field and a description", row.Pattern, row.Mux)
		}
		got = append(got, pathKey{row.Package, row.Mux, *row.Method, row.Pattern})
	}
	if !slices.Equal(got, want) {
		t.Fatalf("mounted paths = %+v, want %+v", got, want)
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
