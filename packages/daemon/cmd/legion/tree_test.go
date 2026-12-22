package main

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/registry"
)

// TestLegionCommandContracts exercises public command effects and compatibility refusals.
func TestLegionCommandContracts(t *testing.T) {
	// Not parallel: the command cases set process-wide environment and state.
	t.Run("config check checks and starts nothing", func(t *testing.T) {
		legions := legionState(t)
		config, _ := workflowConfig(t, 13370, "")
		code, stdout, stderr := legionRun(t, "config", "check", "--config", config)
		if want := demoCheckConfigOK + tmuxCapabilityGaps + tmuxPauseUnavailable; code != 0 || stdout != want || stderr != "" {
			t.Fatalf("legion config check = %d, stdout %q, stderr %q; want 0 and %q", code, stdout, stderr, want)
		}
		if _, found, err := registry.Find(legions, "DEMO"); err != nil || found {
			t.Fatalf("registry.Find = %v, %v, want no entry: a check takes no team", found, err)
		}
	})
	t.Run("start --check-config names config check", func(t *testing.T) {
		legions := legionState(t)
		config, _ := workflowConfig(t, 13370, "")
		code, stdout, stderr := legionRun(t, "start", "--check-config", "--config", config)
		if code != 2 || stdout != "" || stderr != "legion start: --check-config is now \"legion config check\"\n" {
			t.Fatalf("legion start --check-config = %d, stdout %q, stderr %q; want 2 naming legion config check", code, stdout, stderr)
		}
		if _, found, err := registry.Find(legions, "DEMO"); err != nil || found {
			t.Fatalf("registry.Find = %v, %v, want no entry: nothing started", found, err)
		}
	})
	t.Run("config reference prints the key table", func(t *testing.T) {
		code, stdout, stderr := legionRun(t, "config", "reference", "--json")
		var keys []map[string]any
		if code != 0 || stderr != "" || json.Unmarshal([]byte(stdout), &keys) != nil || len(keys) == 0 {
			t.Fatalf("legion config reference --json = %d, stderr %q, stdout %.200q; want 0 and the key table", code, stderr, stdout)
		}
	})
	t.Run("config-reference names config reference", func(t *testing.T) {
		code, stdout, stderr := legionRun(t, "config-reference", "--json")
		if code != 2 || stdout != "" || !strings.Contains(stderr, `"legion config reference"`) {
			t.Fatalf("legion config-reference --json = %d, stdout %q, stderr %q; want 2 naming legion config reference", code, stdout, stderr)
		}
	})
	t.Run("issue status sets the status through the daemon", func(t *testing.T) {
		daemon := newControllerDaemon(t)
		tokenFile := writeFile(t, "operator-token", controllerOperatorToken+"\n")
		code, stdout, stderr := legionRun(t, "issue", "status", "DEMO-1", "todo", "--operator-token-file", tokenFile, "--port", strconv.Itoa(daemon.port), "--sequence", "3")
		if code != 0 {
			t.Fatalf("legion issue status DEMO-1 todo = %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
		}
		if got := daemon.dispatch.writes; !slices.Equal(got, []string{"DEMO-1=todo"}) {
			t.Fatalf("Dispatch was asked for %v, want one write of DEMO-1=todo", got)
		}
	})
	t.Run("status <issue> <status> names issue status", func(t *testing.T) {
		daemon := newControllerDaemon(t)
		tokenFile := writeFile(t, "operator-token", controllerOperatorToken+"\n")
		code, stdout, stderr := legionRun(t, "status", "DEMO-1", "todo", "--operator-token-file", tokenFile, "--port", strconv.Itoa(daemon.port))
		if code != 2 || stdout != "" || !strings.Contains(stderr, `"legion issue status DEMO-1 todo --sequence <n>"`) {
			t.Fatalf("legion status DEMO-1 todo = %d, stdout %q, stderr %q; want 2 naming legion issue status", code, stdout, stderr)
		}
		if requests := daemon.requests(); len(requests) != 0 {
			t.Fatalf("%d requests reached the daemon, want none", len(requests))
		}
	})

}

// legionRun runs `legion args…` in this process and answers what it exited with and printed.
func legionRun(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = run(context.Background(), append([]string{"legion"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}
