package daemon

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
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
		"projects": map[string]any{f.Project: map[string]any{"default_steps": []string{"implementer", "checker"}}}, "admission_cap": 10,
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
	brokerToken := write("broker-token", "placeholder-broker\n")
	kubeconfig := write("kubeconfig", "apiVersion: v1\nkind: Config\n")
	claudeKey := "ANTHROPIC_" + "API_KEY"
	f := layoutCaptureFile{
		Dir: dir, Project: "CLCHECK", StateDir: filepath.Join(dir, "state"), DSN: "postgres://legion@127.0.0.1:5432/legion",
		Bind: "0.0.0.0", AdvertiseHost: "172.18.0.9", Port: 18080, WorkerStreamPort: 18081,
		DaemonURL: "http://172.18.0.9:18082", EnvoyURL: "http://172.18.0.9:18083", DispatchURL: "http://172.18.0.9:18084",
		NatsURLs:       []string{"nats://172.18.0.9:4222"},
		EnvoyTokenFile: envoyToken, OperatorTokenFile: operatorToken,
		Broker:     kindBroker{URL: "https://172.18.0.2:30443", TokenFile: brokerToken},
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
			for _, role := range []claim.Role{claim.RoleImplementer, deploymentChecker} {
				if backend := cfg.WorkerBackends[role]; backend != runtime.BackendClaude {
					t.Errorf("%s's backend is %q, want %q", role, backend, runtime.BackendClaude)
				}
			}
			checker, defined := cfg.RoleOf(deploymentChecker)
			if !defined || checker.Type != planmodel.TypeTesting || checker.PromptFile != filepath.Join(dir, "checker.md") {
				t.Fatalf("the capture's configured checker is %+v, defined=%v", checker, defined)
			}
			if _, err := config.ReadRolePrompt(checker); err != nil {
				t.Fatalf("read the configured checker's prompt: %v", err)
			}
			steps := cfg.Projects[f.Project].RunsByDefault()
			if !slices.Equal(steps, []planmodel.Step{{Role: "implementer"}, {Role: "checker"}}) {
				t.Errorf("the capture's default steps are %v, want implementer checker", steps)
			}
			if want := f.Broker.trustedBy(map[string]any{"env": f.PodEnv})["env"].(map[string]string); !maps.Equal(k.Pod.Env, want) {
				t.Errorf("the capture's Claude model environment is %v, want %v", k.Pod.Env, want)
			}
			if !cfg.DispatchTokenBroker || k.AgentSecrets == nil || k.AgentSecrets.ExchangeAudience != kindBrokerExchangeAudience {
				t.Errorf("the capture is not on the broker: dispatch_token_broker %t, agent_secrets %+v", cfg.DispatchTokenBroker, k.AgentSecrets)
			}
			if k.IdleRelease != (config.IdleReleaseConfig{IdleMinutes: 120, BackstopMinutes: 180}) {
				t.Errorf("the capture's release clocks are %+v, want 120 and 180 minutes", k.IdleRelease)
			}
		})
	}
	for _, row := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"undeclared checker", func(file map[string]any) { delete(file, "roles") }},
		{"unknown checker type", func(file map[string]any) {
			file["roles"].(map[string]any)["checker"].(map[string]any)["type"] = "absent"
		}},
		{"unsupported checker backend", func(file map[string]any) {
			file["worker_backends"].(map[string]any)["checker"] = "absent"
		}},
		// The checker after the implementer attests its work, so the unknown step is the one cause.
		{"unknown task step", func(file map[string]any) {
			file["projects"].(map[string]any)[f.Project].(map[string]any)["default_steps"] = []string{"implementer", "checker", "absent"}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := writeLayoutCaptureConfig(t, f)
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var file map[string]any
			if err := yaml.Unmarshal(body, &file); err != nil {
				t.Fatal(err)
			}
			row.change(file)
			body, err = yaml.Marshal(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := config.Load(path, func(string) string { return "" }); err == nil {
				t.Fatal("the loader accepted a capture whose checker step cannot run")
			}
		})
	}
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

// The capture's setup, run as the pod runs it after the start script's install, wraps the binary
// the generation's `claude` link reaches on either machine, so a capture started through that
// link records the per-platform binary layoutEvidenceMetadata accepts and starts it with the
// debug flags before the agent's own argv. Only the capture root is moved under the test's own
// directory; the stand-in binary records how it was started.
func TestTheClaudePluginLayoutCaptureSetupWrapsTheBinaryTheLinkReaches(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"sh", "node", "readlink"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s in this environment: the setup and its wrapper run on it", tool)
		}
	}
	for _, platform := range []string{"linux-x64", "linux-arm64"} {
		t.Run(platform, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			state, capture, ran := filepath.Join(dir, "state"), filepath.Join(dir, "capture"), filepath.Join(dir, "ran")
			gen := filepath.Join(state, "legion-claude-code", "g2")
			binary := filepath.Join(gen, "node_modules", "@anthropic-ai", "claude-code-"+platform, "claude")
			if err := os.MkdirAll(filepath.Dir(binary), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := execfile.Write(binary, []byte("#!/bin/sh\nprintf '%s\\n' \"$0\" \"$@\" >"+shellQuote(ran)+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("node_modules/@anthropic-ai/claude-code-"+platform+"/claude", filepath.Join(gen, "claude")); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(layoutCaptureSetup, layoutCaptureRoot+"/") {
				t.Fatalf("the setup names no capture root %s to move", layoutCaptureRoot)
			}
			env := append(os.Environ(), "CLAUDE_CONFIG_DIR="+filepath.Join(state, "claude"), "XDG_STATE_HOME="+state,
				"LEGION_GENERATION=2", "LEGION_ROLE=implementer", "LEGION_CLAUDE_SESSION_ID=capture-session")
			setup := exec.Command("/bin/sh", "-ceu", strings.ReplaceAll(layoutCaptureSetup, layoutCaptureRoot+"/", capture+"/"))
			setup.Env = env
			if out, err := setup.CombinedOutput(); err != nil {
				t.Fatalf("the setup failed: %v\n%s", err, out)
			}
			start := exec.Command(filepath.Join(gen, "claude"), "-p", "--verbose")
			start.Env = env
			if out, err := start.CombinedOutput(); err != nil {
				t.Fatalf("starting the generation's link failed: %v\n%s", err, out)
			}
			debug := filepath.Join(capture, "implementer", "g2", "debug.log")
			if got, err := os.ReadFile(ran); err != nil || string(got) != strings.Join([]string{binary + ".real", "--debug", "--debug-file", debug, "-p", "--verbose"}, "\n")+"\n" {
				t.Errorf("the wrapped binary was started as %q (%v), want %s.real with the debug flags before -p --verbose", got, err, binary)
			}
			var metadata layoutWrapperCapture
			body, err := os.ReadFile(filepath.Join(capture, "implementer", "g2", "metadata.json"))
			if err == nil {
				err = json.Unmarshal(body, &metadata)
			}
			if err != nil || metadata.RealClaude != binary+".real" || metadata.RealClaudeBytes <= 0 || metadata.DebugLog != debug {
				t.Errorf("the wrapper recorded %+v (%v), want realClaude %s.real and debugLog %s", metadata, err, binary, debug)
			}
			if argv, err := os.ReadFile(filepath.Join(capture, "implementer", "g2", "argv.nul")); err != nil || string(argv) != "-p\x00--verbose\x00" {
				t.Errorf("the wrapper recorded argv %q (%v), want the agent's own -p --verbose", argv, err)
			}
		})
	}
}
