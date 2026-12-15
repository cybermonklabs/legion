package daemon

// Throwaway (LINUX-2471 spec review): a claude-envoy 7.3.0 Claude Code pane against a daemon built
// at the integration head, under tmux, with the real contract numbers.

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/capabilities/capabilitiestest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// publishedClaudeEnvoy730 is `npm view @sjawhar/claude-envoy@7.3.0 legion.daemonApiVersion`.
const publishedClaudeEnvoy730 = 340

func TestScratchClaudeEnvoy730AgainstTheHeadDaemonUnderTmux(t *testing.T) {
	t.Parallel()
	entries := api.NumberedEntries()
	t.Logf("head daemon: DaemonAPIVersion()=%d LastNumberedContract=%d entries=%d stamped=%t first=%+v last=%+v",
		api.DaemonAPIVersion(), api.LastNumberedContract, len(entries), api.ContractOrderStamped(), entries[0], entries[len(entries)-1])
	if api.DaemonAPIVersion() != 341 || len(entries) != 66 {
		t.Fatalf("DaemonAPIVersion()=%d with %d entries, want 341 with 66", api.DaemonAPIVersion(), len(entries))
	}

	cfg := testConfig(t)
	cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendClaude}
	// The host's LEGION_CLAUDE_PLUGIN_DIR holds a claude-envoy root declaring 340, as an unpacked
	// 7.3.0 tarball does; the tmux boot checks its files (resolveClaude), not its contract.
	tools := t.TempDir()
	pluginDir := capabilitiestest.ClaudeRoot(t, strconv.Itoa(publishedClaudeEnvoy730))
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	o.environ = tmuxBootEnviron(cfg.StateDir,
		toolEnv("claude")+"="+executable(t, tools, "claude"), toolEnv("bun")+"="+executable(t, tools, "bun"),
		claudePluginDirEnv+"="+pluginDir)
	d := startDaemon(t, cfg, o)
	t.Logf("the tmux daemon at %d booted with %s=%s declaring %d", api.DaemonAPIVersion(), claudePluginDirEnv, pluginDir, publishedClaudeEnvoy730)

	d.spawn(architect())
	token := d.spawn(api.SpawnRequest{Tree: "LEGION-1", Issue: "LEGION-2", Role: claim.RoleImplementer, Prompt: "Wait."})
	if first := lastLaunch(t, rt, token); runtime.Of(first.Backend) != runtime.BackendClaude {
		t.Fatalf("the implementer launched on %q, want claude", first.Backend)
	}
	session := "1d6eaf7b-09d2-4233-9e1b-a37d723b6995"
	transcript := filepath.Join(tmux.ClaudeConfigDir(cfg.StateDir, token), "projects", "-work", session+".jsonl")
	want := fmt.Sprintf("pi-legion speaks daemon API contract %d; this daemon requires %d: the daemon is relaunching this process onto the current plugin",
		publishedClaudeEnvoy730, api.DaemonAPIVersion())

	for i := 1; ; i++ {
		launch := lastLaunch(t, rt, token)
		status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
			BootToken: launch.BootToken, SessionID: session, OmpSessionFile: transcript, AgentID: session,
			PluginContract: publishedClaudeEnvoy730,
		}, false)
		t.Logf("registration %d, from the launch of generation %d, declaring %d: HTTP %d %s", i, launch.Generation, publishedClaudeEnvoy730, status, strings.TrimSpace(string(body)))
		if status != http.StatusConflict || !strings.Contains(string(body), want) {
			t.Fatalf("registration %d = %d %s, want 409 naming %q", i, status, body, want)
		}
		testwait.Eventually(t, "the machine's answer to the stale registration", func() bool {
			c := d.claim(token)
			return c.State == string(supervise.StateFailed) || lastLaunch(t, rt, token).Generation > launch.Generation
		})
		c := d.claim(token)
		t.Logf("after registration %d: generation=%d state=%s pluginContract=%d budgets=%+v failure=%+v",
			i, c.Generation, c.State, c.PluginContract, c.Budgets, c.Failure)
		if c.State == string(supervise.StateFailed) {
			if c.Failure == nil || c.Failure.Cause != supervise.CauseStalePlugin {
				t.Fatalf("failed claim's failure = %+v, want cause %s", c.Failure, supervise.CauseStalePlugin)
			}
			break
		}
		if i == 1 && c.Budgets.LaunchFailures != 0 {
			t.Fatalf("the first stale registration was charged: %+v", c.Budgets)
		}
		if i > 1 && c.Budgets.LaunchFailures != i-1 {
			t.Fatalf("after stale registration %d launchFailures=%d, want %d", i, c.Budgets.LaunchFailures, i-1)
		}
		if i > 10 {
			t.Fatalf("still not failed after %d stale registrations", i)
		}
	}
	for _, call := range rt.CallsOf("Resume") {
		if call.Spec.Claim != token {
			continue
		}
		t.Logf("Resume: generation=%d backend=%q resumeSessionFile=%q resumeSessionID=%q previous=%+v",
			call.Spec.Generation, call.Spec.Backend, call.Spec.ResumeSessionFile, call.Spec.ResumeSessionID, call.Previous)
	}
}
