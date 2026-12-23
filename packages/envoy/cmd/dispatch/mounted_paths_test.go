package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestTheProbesMountedAreTheDeclaredRows(t *testing.T) {
	t.Parallel()
	mux := &routing.RecordingMux{}
	mountDispatchHandlers(mux, http.NewServeMux(), metrics.New(), nil, nil, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil)
	if faults := routing.CompareMounts(mux.Mounts, routing.All(), routing.ProcessMux); len(faults) != 0 {
		t.Fatalf("process mount faults: %q", faults)
	}
}

func TestMountedPathsGivesEachPathAMethodAndADescription(t *testing.T) {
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
	for _, row := range output.Paths {
		if row.Method == nil || strings.TrimSpace(row.Serves) == "" {
			t.Fatalf("path %s on the %s mux must have a method field and a description", row.Pattern, row.Mux)
		}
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
