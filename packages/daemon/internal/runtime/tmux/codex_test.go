package tmux

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestTheSettingsOfAStandaloneSessionReachNoCodexPane(t *testing.T) {
	t.Parallel()
	spec := testSpec()
	spec.Backend = runtime.BackendCodex
	in := PaneInputs{OperatorEnv: map[string]string{"CODEX_HOME": "/standalone", "AGENT_SESSION_OMP_ID": "standalone"}}
	if pairs := panePairs(spec, in, nil); slices.Contains(pairs, "CODEX_HOME=/standalone") || slices.Contains(pairs, "AGENT_SESSION_OMP_ID=standalone") {
		t.Fatal("the Codex pane carried the standalone session settings")
	}
	if pairs := panePairs(testSpec(), in, nil); !slices.Contains(pairs, "CODEX_HOME=/standalone") || !slices.Contains(pairs, "AGENT_SESSION_OMP_ID=standalone") {
		t.Fatal("the Oh My Pi pane lost the operator's existing session settings")
	}
}

func TestCodexTmuxCarriesOnlyTheBrokerCredentialInputs(t *testing.T) {
	spec := testSpec()
	spec.Backend = runtime.BackendCodex
	spec.Env = map[string]string{
		"AGENT_SECRETS_KEY_DIR": "/untrusted/key-dir", "LEGION_CODEX_PANE_RECEIPT": "/untrusted/receipt",
		"ENVOY_TOKEN_FILE": "/untrusted/spec-envoy", "NATS_NKEY_SEED": "/untrusted/spec-nats",
	}
	spec.Secrets = map[string]string{
		"DISPATCH_TOKEN": "fixture-dispatch", "ENVOY_TOKEN": "fixture-envoy", "NATS_NKEY_SEED": "fixture-nats",
		"LEGION_GIT_ORIGIN_CA": "fixture-ca",
	}
	projected := secretFiles("/state", spec)
	var names []string
	for _, file := range projected {
		names = append(names, file.Variable)
	}
	if !slices.Equal(names, []string{"LEGION_BOOT_TOKEN", "LEGION_GIT_ORIGIN_CA"}) {
		t.Fatalf("Codex projected files for %v, want only the boot token and Git CA", names)
	}
	for _, backend := range []runtime.Backend{runtime.BackendOmp, runtime.BackendClaude} {
		legacy := spec
		legacy.Backend = backend
		files := secretFiles("/state", legacy)
		for _, name := range []string{"ENVOY_TOKEN", "NATS_NKEY_SEED"} {
			if !slices.ContainsFunc(files, func(file runtime.SecretFile) bool { return file.Variable == name }) {
				t.Errorf("%s lost its existing %s file", backend, name)
			}
		}
	}
	broker := []string{
		"DISPATCH_TOKEN_BROKER=1", "AGENT_SECRETS_MACHINE_IDENTITY=pane", "AGENT_SECRETS_URL=https://broker.example",
		"AGENT_SECRETS_KEY_DIR=/trusted/key-dir", "LEGION_CODEX_PANE_RECEIPT=/trusted/receipt",
	}
	in := PaneInputs{
		DispatchURL: "https://dispatch.example", DispatchTokenFile: "/untrusted/dispatch",
		OperatorEnv: map[string]string{
			"AGENT_SECRETS_MACHINE_TOKEN_FILE": "/untrusted/machine-token", "DISPATCH_TOKEN_BROKER": "0",
			"ENVOY_TOKEN": "/untrusted/operator-envoy", "NATS_NKEY_SEED_FILE": "/untrusted/operator-nats",
		},
		DispatchBroker: broker,
	}
	files := append(projected, runtime.SecretFile{Variable: "ENVOY_TOKEN", Path: "/untrusted/launch-envoy"},
		runtime.SecretFile{Variable: "NATS_NKEY_SEED", Path: "/untrusted/launch-nats"},
		runtime.SecretFile{Variable: "DISPATCH_TOKEN", Path: "/untrusted/launch-token"})
	pairs := panePairs(spec, in, files)
	for _, pair := range broker {
		if !slices.Contains(pairs, pair) {
			t.Errorf("missing broker assignment %q", pair)
		}
	}
	for _, pair := range pairs {
		if strings.Contains(pair, "/untrusted/") || pair == "DISPATCH_TOKEN_BROKER=0" {
			t.Errorf("pane includes an untrusted credential assignment %q", pair)
		}
	}
	r := Runtime{ownEnviron: []string{
		"AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE=/untrusted/signin", "AGENT_SECRETS_CUSTOM_FILE=/untrusted/other",
		"ENVOY_TOKEN=fixture-envoy", "ENVOY_TOKEN_FILE=/untrusted/inherited-envoy",
		"NATS_NKEY_SEED=fixture-nats", "NATS_NKEY_SEED_FILE=/untrusted/inherited-nats",
	}}
	unset := r.codexPaneUnsets(broker)
	for _, name := range []string{
		"AGENT_SECRETS_MACHINE_TOKEN_FILE", "AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE", "AGENT_SECRETS_CUSTOM_FILE",
		"DISPATCH_TOKEN", "DISPATCH_TOKEN_FILE", "ENVOY_TOKEN", "ENVOY_TOKEN_FILE",
		"NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE", "NATS_DAEMON_NKEY_SEED", "NATS_DAEMON_NKEY_SEED_FILE",
	} {
		if !slices.Contains(unset, name) {
			t.Errorf("the shim would inherit %s", name)
		}
	}
	for _, pair := range broker {
		name, _, _ := strings.Cut(pair, "=")
		if slices.Contains(unset, name) {
			t.Errorf("the shim would lose the broker's %s", name)
		}
	}
}

func TestCodexTmuxRuntimeNeedsNoSharedDispatchBearerUntilClaudeIsSelected(t *testing.T) {
	opts := paneEnvOptions(t, nil, nil)
	opts.Environ, _ = brokerEnviron(t, "https://broker.example")
	opts.DispatchURL, opts.DispatchTokenBroker = "https://dispatch.example", true
	opts.Launchers[runtime.BackendCodex] = NewCodexLauncher(runtime.CodexInstall{}, "https://models.example/v1", "codex-example", "/var/run/operator/token")
	r, err := New(opts)
	if err != nil || r.dispatchToken != "" || r.paneBroker == nil {
		t.Fatalf("Codex and Oh My Pi with a broker and no shared bearer: %v", err)
	}
	opts.Launchers[runtime.BackendClaude] = NewClaudeLauncher(testClaude)
	if _, err := New(opts); err == nil || !strings.Contains(err.Error(), "Dispatch URL and token file") {
		t.Fatalf("Claude and Codex without a shared bearer: %v", err)
	}
}
