package daemon

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The Claude plugin-layout capture boots twice on the legion.yaml written here. This writer is
// untagged so the real loader checks both boots' files without starting a daemon or a cluster.

const layoutOlderImage = "ghcr.io/cybermonklabs/legion-worker@sha256:fda4e706d26a5b15a9a5b5dd8bf4f644e3c09fd6605c28ee2607d3fc8d632632"

// layoutPodCaptureRoot is where the setup command's wrapper writes, on the issue's volume.
const layoutPodCaptureRoot = "/legion/scratch/claude-plugin-layout/implementer"

// layoutCaptureFile is one boot's configuration: the run's own services, credentials, model
// environment and cluster, with only Image changing between boots. Every path is absolute.
type layoutCaptureFile struct {
	Dir, Project, StateDir, DSN                     string
	Bind, AdvertiseHost                             string
	Port, WorkerStreamPort                          int
	DaemonURL, EnvoyURL, DispatchURL                string
	NatsURLs                                        []string
	EnvoyTokenFile, OperatorTokenFile, DispatchFile string
	Image, Kubeconfig, Context                      string
	PodEnv, ProviderKeys                            map[string]string
}

// writeLayoutCaptureConfig writes f's legion.yaml under f.Dir and answers its path.
func writeLayoutCaptureConfig(t testing.TB, f layoutCaptureFile) string {
	t.Helper()
	// Quote the opaque script: yaml.v3's literal form drops its initial newline even at indent 2.
	setupScript := &yaml.Node{
		Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: layoutCaptureSetup,
	}
	file := map[string]any{
		"project": f.Project, "controller": string(config.ControllerLaunchOperator), "postgres_dsn": f.DSN, "state_dir": f.StateDir,
		"bind": f.Bind, "advertise_host": f.AdvertiseHost, "port": f.Port, "worker_stream_port": f.WorkerStreamPort,
		"daemon_url": f.DaemonURL, "envoy_url": f.EnvoyURL, "envoy_token_file": f.EnvoyTokenFile,
		"operator_token_file": f.OperatorTokenFile, "dispatch_url": f.DispatchURL, "dispatch_token_file": f.DispatchFile,
		"nats_urls": f.NatsURLs, "worker_boot_timeout_seconds": 600, "worker_wakes_per_minute": 0,
		"projects": map[string]any{f.Project: map[string]any{}}, "admission_cap": 10,
		// overrides.workflowTokens stands in for both Apps, so neither key signs anything.
		"github_apps": map[string]any{
			"implement": map[string]string{"app_id": "1", "private_key": "implement-test-key"},
			"review":    map[string]string{"app_id": "2", "private_key": "review-test-key"},
		},
		"worker_backends": map[string]string{string(claim.RoleImplementer): string(runtime.BackendClaude)},
		"provider_keys":   f.ProviderKeys,
		"runtime": map[string]any{"kubernetes": map[string]any{
			"namespace": roleProfileNamespace, "image": f.Image, "storage_class": "standard", "kubeconfig": f.Kubeconfig, "context": f.Context,
			"session_store": "postgres", "session_dsn_secret": "SESSION_DSN", "setup": []any{"/bin/sh", "-ceu", setupScript},
			"resources": map[string]any{"issue": kindSmallResources}, "pod": map[string]any{"env": f.PodEnv},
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

// The head boot replaces the older boot's file at the same path, keeping its state and store.
func TestTheClaudePluginLayoutProofsFilesLoad(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	envoyToken := write("envoy-token", "placeholder-envoy\n")
	operatorToken := write("operator-token", "placeholder-operator\n")
	dispatchToken := write("dispatch-token", "placeholder-dispatch\n")
	kubeconfig := write("kubeconfig", "apiVersion: v1\nkind: Config\n")
	claudeKey := "ANTHROPIC_" + "API_KEY"
	f := layoutCaptureFile{
		Dir: dir, Project: "CLCHECK", StateDir: filepath.Join(dir, "state"), DSN: "postgres://legion@127.0.0.1:5432/legion",
		Bind: "0.0.0.0", AdvertiseHost: "172.18.0.9", Port: 18080, WorkerStreamPort: 18081,
		DaemonURL: "http://172.18.0.9:18082", EnvoyURL: "http://172.18.0.9:18083", DispatchURL: "http://172.18.0.9:18084",
		NatsURLs:       []string{"nats://172.18.0.9:4222"},
		EnvoyTokenFile: envoyToken, OperatorTokenFile: operatorToken, DispatchFile: dispatchToken,
		Kubeconfig: kubeconfig, Context: "kind-claude-plugin-layout",
		PodEnv: map[string]string{
			"ANTHROPIC_BASE_URL": "http://172.18.0.9:18085", "ANTHROPIC_MODEL": "claude-model",
			"DISABLE_AUTOUPDATER": "1", "DISABLE_TELEMETRY": "1", "DISABLE_ERROR_REPORTING": "1",
		},
		ProviderKeys: map[string]string{claudeKey: "ANTHROPIC_API_KEY_STANDIN"},
	}
	for _, boot := range []struct{ name, image string }{
		{"older", layoutOlderImage},
		{"head", "ghcr.io/cybermonklabs/legion-worker@sha256:" + strings.Repeat("b", 64)},
	} {
		t.Run(boot.name, func(t *testing.T) {
			f.Image = boot.image
			cfg := loadRoleProfileConfig(t, writeLayoutCaptureConfig(t, f))
			k := cfg.Runtime.Kubernetes
			if cfg.Runtime.Name != "kubernetes" || k == nil {
				t.Fatal("the capture's file loads no Kubernetes runtime")
			}
			if k.Image != boot.image {
				t.Errorf("the capture's worker image is %q, want %q", k.Image, boot.image)
			}
			if !slices.Equal(k.Setup, []string{"/bin/sh", "-ceu", layoutCaptureSetup}) {
				t.Error("the capture's setup argv and complete wrapper did not round-trip byte-for-byte")
			}
			if backend := cfg.WorkerBackends[claim.RoleImplementer]; backend != runtime.BackendClaude {
				t.Errorf("the implementer's backend is %q, want %q", backend, runtime.BackendClaude)
			}
			if !maps.Equal(k.Pod.Env, f.PodEnv) {
				t.Errorf("the capture's Claude model environment is %v, want %v", k.Pod.Env, f.PodEnv)
			}
			if k.IdleRelease != (config.IdleReleaseConfig{IdleMinutes: 120, BackstopMinutes: 180}) {
				t.Errorf("the capture's release clocks are %+v, want 120 and 180 minutes", k.IdleRelease)
			}
		})
	}
}

// layoutCaptureSetup runs after the generation's pinned real Claude Code is installed. It moves
// only that executable aside, never an image or plugin file, and puts a wrapper at its path. The
// wrapper records the words it was given (NUL-delimited) and an allowlist of effective environment
// values, then execs the real executable with --debug added. Only a generation's first exec owns
// its argv, metadata and debug boundary; any later exec is recorded beside them. Before that first
// exec, the session's previous debug log is moved aside, so the debug log read for a generation
// starts at that generation even when it resumes the same session.
const layoutCaptureSetup = `
# Only a Claude launch is told CLAUDE_CONFIG_DIR; any other role's start is left unchanged.
[ -n "${CLAUDE_CONFIG_DIR:-}" ] || exit 0
bin="$XDG_STATE_HOME/legion-claude-code/g$LEGION_GENERATION/node_modules/@anthropic-ai/claude-code-linux-x64/claude"
test -x "$bin"
test ! -e "$bin.real"
mv -- "$bin" "$bin.real"
cat >"$bin" <<'WRAPPER'
#!/bin/sh
set -eu
umask 077
root=` + layoutPodCaptureRoot + `
capture="$root/g$LEGION_GENERATION"
mkdir -p "$root"
if ! mkdir "$capture" 2>/dev/null; then
  printf '%s\000' "$@" >"$capture/extra-$$.argv.nul"
  exec "$0.real" --debug "$@"
fi
printf '%s\000' "$@" >"$capture/argv.nul"
node - "$capture" "$0.real" <<'NODE'
const fs = require('fs');
const path = require('path');
const [capture, realClaude] = process.argv.slice(2);
const env = {};
for (const name of ['LEGION_GENERATION', 'LEGION_CLAUDE_SESSION_ID', 'CLAUDE_CONFIG_DIR', 'XDG_STATE_HOME',
  'LEGION_STALL_RESUME_MS', 'LEGION_STALL_REMINDER_MS', 'LEGION_STALL_WAITING_MS',
  'ANTHROPIC_BASE_URL', 'ANTHROPIC_MODEL', 'DISABLE_AUTOUPDATER', 'DISABLE_TELEMETRY', 'DISABLE_ERROR_REPORTING']) {
  if (process.env[name] !== undefined) env[name] = process.env[name];
}
const debugLog = path.join(env.CLAUDE_CONFIG_DIR, 'debug', env.LEGION_CLAUDE_SESSION_ID + '.txt');
let debugBoundary = 'absent';
let previous = false;
try {
  fs.lstatSync(debugLog);
  previous = true;
} catch (error) {
  if (error.code !== 'ENOENT') throw error;
}
if (previous) {
  fs.renameSync(debugLog, path.join(capture, 'previous-session-debug.txt'));
  debugBoundary = 'rotated-previous-session-log';
}
const stat = fs.statSync(realClaude);
fs.writeFileSync(path.join(capture, 'metadata.json'), JSON.stringify({
  generation: env.LEGION_GENERATION, session: env.LEGION_CLAUDE_SESSION_ID, env,
  realClaude, realClaudeBytes: stat.size, realClaudeMode: stat.mode, addedArgv: ['--debug'],
  debugLog, debugBoundary, startedAt: new Date().toISOString()
}, null, 2) + '\n', {mode: 0o600});
NODE
exec "$0.real" --debug "$@"
WRAPPER
chmod 700 "$bin"
`
