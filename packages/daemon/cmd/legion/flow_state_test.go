package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestStateFlowLines(t *testing.T) {
	t.Parallel()
	const body = `{"daemon":{"project":"LEGION"},"issues":{},"admission":{"flow":{"holds":true,"runs":[],"entries":[],"repositories":[
		{"repo":"acme/widgets","inFlight":281,"delivered":79,"targetHours":"85.5","limit":"281","holding":true,"since":"2026-12-23T10:30:00Z","reasons":[]},
		{"repo":"acme/other","inFlight":2,"delivered":1,"targetHours":null,"limit":null,"holding":false,"since":null,"reasons":[]},
		{"repo":"acme/tools","inFlight":5,"delivered":1,"targetHours":"1000000000000000000000000000000","limit":"41666666666666666666666666666","holding":false,"since":null,"reasons":["repository-unread"]}]}}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/legion/v1/state" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	defer server.Close()
	code, out, stderr := legionIn(t, t.TempDir(), map[string]string{"LEGION_DAEMON_URL": server.URL}, "", "state")
	if code != 0 {
		t.Fatalf("legion state: got exit %d and %s, want exit 0", code, stderr)
	}
	var got []string
	for line := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(line, "flow ") {
			got = append(got, line)
		}
	}
	want := []string{
		"flow acme/widgets: 281 in flight, 79 delivered in 24h, target 85.5h, limit 281, holding since 2026-12-23T10:30:00Z",
		"flow acme/other: 2 in flight, 1 delivered in 24h, target unset, limit off, not holding",
		"flow acme/tools: 5 in flight, 1 delivered in 24h, target 1000000000000000000000000000000h, limit 41666666666666666666666666666, unknown (repository-unread)",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("flow lines: got %q, want %q", got, want)
	}
}
