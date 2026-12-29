package gcp_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

const listenerLoopback = "http://127.0.0.1:9020"

func TestClusteredNatsHubListenerStartupProbePassesOnlyOnTheSample(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"curl", "grep"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is not on PATH; the listener's image carries it, and this test fails rather than skips", tool)
		}
	}
	template := deploymentPodTemplate(t, runClusteredHub(t, clusteredArgs()), clusteredListenerName)
	probe := podContainer(t, template, "listener")["startupProbe"].(map[string]any)
	command := probe["exec"].(map[string]any)["command"].([]any)
	require.Len(t, command, 3, "the startup probe is a shell's -c of one script")
	require.Equal(t, []any{"/bin/sh", "-c"}, command[:2], "the startup probe runs its script under /bin/sh")
	script := command[2].(string)
	require.Equal(t, 1, strings.Count(script, listenerLoopback), "the script names the listener's loopback once: %s", script)

	described := "# HELP envoy_active_interests Number of active interest subscriptions\n# TYPE envoy_active_interests gauge\n"
	sampled := described + "envoy_active_interests 3\n"
	for _, row := range []struct {
		name   string
		status int
		body   string
		exit   int
	}{
		{"the sample line", http.StatusOK, sampled, 0},
		{"only the HELP and TYPE lines", http.StatusOK, described, 1},
		{"a 503", http.StatusServiceUnavailable, sampled, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			var scrapes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/metrics" {
					http.NotFound(w, r)
					return
				}
				scrapes.Add(1)
				w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
				w.WriteHeader(row.status)
				fakeAnswer(w, row.body)
			}))
			defer server.Close()
			exit, stderr := runStartupScript(t, strings.ReplaceAll(script, listenerLoopback, server.URL))
			require.Equal(t, row.exit, exit, "the script's exit for %s (stderr %q)", row.name, stderr)
			require.Equal(t, int32(1), scrapes.Load(), "the script scraped the server's /metrics once")
		})
	}
	t.Run("no server", func(t *testing.T) {
		closed := "http://" + testport.Refused(t)
		exit, stderr := runStartupScript(t, strings.ReplaceAll(script, listenerLoopback, closed))
		require.Equal(t, 1, exit, "the script's exit with nothing listening at %s (stderr %q)", closed, stderr)
	})
}

func runStartupScript(t *testing.T, script string) (int, string) {
	t.Helper()
	cmd := gcp.ShellCommand(t, "-c", script)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, stderr.String()
	case errors.As(err, &exit):
		return exit.ExitCode(), stderr.String()
	default:
		t.Fatalf("run the startup probe's script: %v", err)
		return 0, ""
	}
}
