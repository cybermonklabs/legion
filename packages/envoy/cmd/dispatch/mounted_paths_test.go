package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestTheProbesMountedAreTheDeclaredRows(t *testing.T) {
	t.Parallel()
	mux := &processRecordingMux{}
	mountDispatchHandlers(mux, http.NewServeMux(), metrics.New(), nil, nil, nil, nil, "", nil, issuers{}, nil)
	if faults := routing.CompareMounts(mux.mounts, routing.All(), routing.ProcessMux); len(faults) != 0 {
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
		{routes, "router", "", "/api/github/rest/"},
		{routes, "router", "GET", "/auth/_dev/signin"},
		{routes, "router", "GET", "/auth/callback"},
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

type processRecordingMux struct {
	mounts []routing.RecordedMount
}

var _ api.RouteMux = (*processRecordingMux)(nil)
var _ routing.MountRecorder = (*processRecordingMux)(nil)

func (m *processRecordingMux) Handle(pattern string, _ http.Handler) {
	m.mounts = append(m.mounts, routing.RecordedMount{Pattern: pattern})
}

func (m *processRecordingMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	m.Handle(pattern, http.HandlerFunc(handler))
}

func (m *processRecordingMux) RecordMount(row routing.Row, mounterPackage string) {
	last := &m.mounts[len(m.mounts)-1]
	last.Row, last.MounterPackage = row, mounterPackage
}
