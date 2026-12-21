//go:build e2e

package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type layoutCaptureFile struct {
	Dir, Project, StateDir, DSN       string
	Bind, AdvertiseHost               string
	Port, WorkerStreamPort            int
	DaemonURL, EnvoyURL, DispatchURL  string
	NatsURLs                          []string
	EnvoyTokenFile, OperatorTokenFile string
	Image, Kubeconfig, Context        string
	PodEnv, ProviderKeys              map[string]string
	Broker                            kindBroker
}

func writeLayoutCaptureConfig(t testing.TB, f layoutCaptureFile) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.Dir, "checker.md"), []byte(layoutCheckerPrompt), 0o600); err != nil {
		t.Fatalf("write the configured checker's prompt: %v", err)
	}
	// Quote the opaque script: yaml.v3's literal form drops its initial newline even at indent 2.
	setupScript := &yaml.Node{
		Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: layoutCaptureSetup,
	}
	file := map[string]any{
		"project": f.Project, "controller": string(config.ControllerLaunchOperator), "postgres_dsn": f.DSN, "state_dir": f.StateDir,
		"bind": f.Bind, "advertise_host": f.AdvertiseHost, "port": f.Port, "worker_stream_port": f.WorkerStreamPort,
		"daemon_url": f.DaemonURL, "envoy_url": f.EnvoyURL, "envoy_token_file": f.EnvoyTokenFile,
		"operator_token_file": f.OperatorTokenFile, "dispatch_url": f.DispatchURL, "dispatch_token_broker": true,
		"nats_urls": f.NatsURLs, "worker_boot_timeout_seconds": 600, "worker_wakes_per_minute": 0,
		"projects": map[string]any{f.Project: map[string]any{"default_steps": []string{"implementer", "checker", "acceptance:owner"}}}, "admission_cap": 10,
		// overrides.workflowTokens stands in for both Apps, so neither key signs anything.
		"github_apps": map[string]any{
			"implement": map[string]string{"app_id": "1", "private_key": "implement-test-key"},
			"review":    map[string]string{"app_id": "2", "private_key": "review-test-key"},
		},
		"roles": map[string]any{"checker": map[string]string{"type": "testing", "prompt_file": "checker.md"}},
		"worker_backends": map[string]string{
			string(claim.RoleImplementer): string(runtime.BackendClaude), string(deploymentChecker): string(runtime.BackendClaude),
		},
		"provider_keys": f.ProviderKeys,
		"runtime": map[string]any{"kubernetes": map[string]any{
			"namespace": roleProfileNamespace, "image": f.Image, "storage_class": "standard", "kubeconfig": f.Kubeconfig, "context": f.Context,
			"session_store": "postgres", "session_dsn_secret": "SESSION_DSN", "setup": []any{"/bin/sh", "-ceu", setupScript},
			"resources": map[string]any{"issue": kindSmallResources}, "pod": f.Broker.trustedBy(map[string]any{"env": f.PodEnv}),
			"agent_secrets": f.Broker.agentSecrets(),
			// Above the 90-minute driver deadline, so no idle release takes a pod during capture.
			"idle_release": map[string]int{"idle_minutes": 120, "backstop_minutes": 180},
		}},
	}
	var body bytes.Buffer
	encoder := yaml.NewEncoder(&body)
	encoder.SetIndent(2)
	if err := encoder.Encode(file); err != nil {
		t.Fatalf("encode the capture's legion.yaml: %v", err)
	}
	if err := encoder.Close(); err != nil {
		t.Fatalf("close the capture's legion.yaml encoder: %v", err)
	}
	path := filepath.Join(f.Dir, "legion.yaml")
	if err := os.WriteFile(path, body.Bytes(), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

const layoutCheckerPrompt = "You are the configured checker. Read the task and end your turn with one line saying you wait on the capture driver. Call no tool.\n"
const layoutCaptureRoot = "/legion/scratch/claude-plugin-layout"

// A generation-local explicit debug file keeps startup and resumed-session logging together
// without changing the session or its configuration. Only the generation's first exec owns the
// captured argv, metadata and debug log; later execs keep separate evidence. The agent command
// names the generation's `claude` link, so the setup wraps the per-platform binary the link
// reaches, and the wrapper finds the real binary beside the file the link resolves to, not beside
// the link it was started by.
const layoutCaptureSetup = `
[ -n "${CLAUDE_CONFIG_DIR:-}" ] || exit 0
bin=$(readlink -f -- "$XDG_STATE_HOME/legion-claude-code/g$LEGION_GENERATION/claude")
test -x "$bin"
test ! -e "$bin.real"
mv -- "$bin" "$bin.real"
cat >"$bin" <<'WRAPPER'
#!/bin/sh
set -eu
umask 077
real=$(readlink -f -- "$0").real
root=` + layoutCaptureRoot + `/$LEGION_ROLE
capture="$root/g$LEGION_GENERATION"
mkdir -p "$root"
if ! mkdir "$capture" 2>/dev/null; then
  printf '%s\000' "$@" >"$capture/extra-$$.argv.nul"
  exec "$real" --debug --debug-file "$capture/extra-$$.debug.log" "$@"
fi
printf '%s\000' "$@" >"$capture/argv.nul"
node - "$capture" "$real" <<'NODE'
const fs = require('fs');
const path = require('path');
const [capture, realClaude] = process.argv.slice(2);
const env = {};
for (const name of ['LEGION_ROLE', 'LEGION_GENERATION', 'LEGION_CLAUDE_SESSION_ID', 'CLAUDE_CONFIG_DIR', 'XDG_STATE_HOME',
  'LEGION_STALL_RESUME_MS', 'LEGION_STALL_REMINDER_MS',
  'ANTHROPIC_BASE_URL', 'ANTHROPIC_MODEL', 'DISABLE_AUTOUPDATER', 'DISABLE_TELEMETRY', 'DISABLE_ERROR_REPORTING']) {
  if (process.env[name] !== undefined) env[name] = process.env[name];
}
const debugLog = path.join(capture, 'debug.log');
const debugBoundary = 'generation-local-explicit-file';
const stat = fs.statSync(realClaude);
fs.writeFileSync(path.join(capture, 'metadata.json'), JSON.stringify({
  generation: env.LEGION_GENERATION, session: env.LEGION_CLAUDE_SESSION_ID, env,
  realClaude, realClaudeBytes: stat.size, realClaudeMode: stat.mode, addedArgv: ['--debug', '--debug-file', debugLog],
  debugLog, debugBoundary, startedAt: new Date().toISOString()
}, null, 2) + '\n', {mode: 0o600});
NODE
exec "$real" --debug --debug-file "$capture/debug.log" "$@"
WRAPPER
chmod 700 "$bin"
`
