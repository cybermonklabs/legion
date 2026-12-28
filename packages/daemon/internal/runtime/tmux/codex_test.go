package tmux

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestCodexTmuxBootstrapsItsOwnHouseAndRefusesForeignRollouts(t *testing.T) {
	dir := t.TempDir()
	write := func(path, body string, mode os.FileMode) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	plugin := filepath.Join(dir, "plugin")
	write(filepath.Join(plugin, ".codex-plugin", "plugin.json"), "{}", 0o600)
	write(filepath.Join(plugin, "hooks", "hooks.json"), "{}", 0o600)
	write(filepath.Join(plugin, "dist", "envoy-channel.js"), "", 0o600)
	roleEntry := write(filepath.Join(dir, "legion", "codex-role-server.js"), "", 0o600)
	prompt := write(filepath.Join(dir, "system-prompt.md"), "Implement the current phase.", 0o600)
	bun := write(filepath.Join(dir, "tools", "bun-pinned"), "#!/bin/sh\nprintf '%s\\n' pinned-bun\n", 0o700)
	gh := write(filepath.Join(dir, "wrappers", "gh"), "#!/bin/sh\nprintf '%s\\n' wrapped-gh\n", 0o700)
	legion := write(filepath.Join(dir, "legion-bin"), `#!/bin/sh
set -eu
[ "$1" = codex-bridge ] && [ "$2" = -- ] && [ "$3" = /bin/true ] && [ "$4" = app-server ]
[ -f "$LEGION_CODEX_MARKETPLACE" ] && [ -z "${AGENT_SESSION_OMP_ID:-}" ]
[ "$LEGION_CODEX_LEGION_BINARY" = "$0" ]
[ -L "$(command -v bun)" ] && [ "$(readlink "$(command -v bun)")" = "$LEGION_CODEX_BUN" ]
[ "$(bun)" = pinned-bun ] && [ "$(gh)" = wrapped-gh ]
printf '%s\n' "$CODEX_HOME"
`, 0o700)
	install := runtime.CodexInstall{Binary: "/bin/true", Bun: bun, Plugin: plugin, RoleEntry: roleEntry}
	token := filepath.Join(dir, "gateway-token")
	launcher := NewCodexLauncher(install, "https://models.example/v1", "codex-example", token)
	spec := testSpec()
	spec.Backend, spec.Role, spec.Claim = "codex", claim.RoleImplementer, "legion-omp-legion-43-implementer"
	spec.Repository = ghrepo.MustParse("example/widgets")
	spec.Model = "openai/gpt-6.2-sol-daybreak:xhigh"
	host := Host{StateDir: dir, Legion: legion}
	run := func(spec runtime.SpawnSpec) (string, error) {
		t.Helper()
		inner, pairs, err := launcher.Launch(spec, host, prompt)
		if err != nil {
			return "", err
		}
		cmd := exec.Command("/bin/sh", "-c", inner)
		cmd.Env = []string{
			"PATH=" + filepath.Dir(gh) + ":/usr/bin:/bin", "AGENT_SESSION_OMP_ID=standalone",
			"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=core.hooksPath", "GIT_CONFIG_VALUE_0=/fixture/hooks",
			"GIT_CONFIG_KEY_1=core.fsmonitor", "GIT_CONFIG_VALUE_1=",
			"GH_CONFIG_DIR=/fixture/gh",
		}
		for i := 1; i < len(pairs); i += 2 {
			cmd.Env = append(cmd.Env, pairs[i])
		}
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	if out, err := run(spec); err == nil || !strings.Contains(out, "readable gateway credential file") {
		t.Fatalf("boot without gateway credential = %q, %v", out, err)
	}
	write(token, "fixture-credential", 0o600)
	if err := os.Chmod(bun, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := run(spec); err == nil || !strings.Contains(out, "bundle is incomplete") {
		t.Fatalf("boot with non-executable Bun = %q, %v", out, err)
	}
	if err := os.Chmod(bun, 0o700); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "codex", string(spec.Claim), "2")
	if got, err := run(spec); err != nil || got != home {
		t.Fatalf("boot = %q, %v, want %s", got, err, home)
	}
	if info, err := os.Stat(home); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("launch home must be private: %v, %v", info, err)
	}
	cfg, err := os.ReadFile(filepath.Join(home, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`wire_api = "responses"`, `base_url = "https://models.example/v1"`, `model = "gpt-6.2-sol-daybreak"`, `model_reasoning_effort = "xhigh"`,
		`command = "/bin/cat"`, `args = ["` + token + `"]`, `refresh_interval_ms = 300000`, `model_instructions_file = "` + prompt + `"`,
		`"GH_CONFIG_DIR"`, `"LEGION_GH_OWNERS_DIR"`, `"LEGION_GH_PATH"`, `"GIT_TERMINAL_PROMPT"`,
		`"GIT_CONFIG_COUNT"`, `"GIT_CONFIG_KEY_0"`, `"GIT_CONFIG_VALUE_0"`, `"GIT_CONFIG_KEY_1"`, `"GIT_CONFIG_VALUE_1"`,
	} {
		if !strings.Contains(string(cfg), want) {
			t.Errorf("configuration is missing %s", want)
		}
	}
	if strings.Contains(string(cfg), "fixture-credential") {
		t.Fatal("host wrote a gateway credential to the native configuration")
	}
	if strings.Contains(string(cfg), "/fixture/") || strings.Contains(string(cfg), `"GIT_CONFIG_KEY_2"`) {
		t.Fatal("the MCP allowlist contains a role environment value or an undeclared Git pair")
	}
	invalid := spec
	invalid.Model = "anthropic/claude:xhigh"
	if _, _, err := launcher.Launch(invalid, host, prompt); err == nil || !strings.Contains(err.Error(), "openai/") {
		t.Fatalf("tmux fell back from a foreign provider selector: %v", err)
	}
	clone := filepath.Join(dir, "repos", "github.com", "example", "widgets")
	wantRoots := "[permissions.legion_worker.workspace_roots]\n" +
		`"` + filepath.Join(clone, ".git") + "\" = true\n" +
		`"` + filepath.Join(clone, ".jj") + `" = true`
	if !strings.Contains(string(cfg), wantRoots) || strings.Contains(string(cfg), filepath.Join(dir, "workspaces")) {
		t.Fatalf("native write roots must cover the exact repository metadata and no shared workspace parent")
	}
	in := PaneInputs{OperatorEnv: map[string]string{"CODEX_HOME": "/standalone", "AGENT_SESSION_OMP_ID": "standalone"}}
	if pairs := panePairs(spec, in, nil); slices.Contains(pairs, "CODEX_HOME=/standalone") || slices.Contains(pairs, "AGENT_SESSION_OMP_ID=standalone") {
		t.Fatal("the Codex pane carried the standalone session settings")
	}
	if pairs := panePairs(testSpec(), in, nil); !slices.Contains(pairs, "CODEX_HOME=/standalone") || !slices.Contains(pairs, "AGENT_SESSION_OMP_ID=standalone") {
		t.Fatal("the Oh My Pi pane lost the operator's existing session settings")
	}

	spec.Generation++
	spec.ResumeSessionID = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"
	name := "rollout-2026-01-01T12-00-00-" + spec.ResumeSessionID + ".jsonl"
	foreign := write(filepath.Join(dir, "codex", "another-claim", "2", "sessions", name), "foreign rollout", 0o600)
	spec.ResumeSessionFile = foreign
	if _, _, err := launcher.Launch(spec, host, prompt); err == nil || !strings.Contains(err.Error(), "outside the claim's Codex home") {
		t.Fatalf("launch of a foreign rollout: %v", err)
	}
	write(filepath.Join(home, "thread-2.json"), "{}", 0o600)
	if err := os.MkdirAll(filepath.Join(home, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	spec.ResumeSessionFile = filepath.Join(home, "sessions", name)
	if err := os.Symlink(foreign, spec.ResumeSessionFile); err != nil {
		t.Fatal(err)
	}
	if out, err := run(spec); err == nil || !strings.Contains(out, "symbolic link") {
		t.Fatalf("boot through a symlink to a foreign rollout = %q, %v", out, err)
	}
	if err := os.Remove(spec.ResumeSessionFile); err != nil {
		t.Fatal(err)
	}
	write(spec.ResumeSessionFile, "local rollout", 0o600)
	if got, err := run(spec); err != nil || got != home {
		t.Fatalf("resume = %q, %v, want original home %s", got, err, home)
	}
	_, pairs, err := launcher.Launch(spec, host, prompt)
	if err != nil || !slices.Contains(pairs, "LEGION_CODEX_THREAD_FILE="+filepath.Join(home, "thread-3.json")) {
		t.Fatalf("the resumed generation has no new receipt path: %q, %v", pairs, err)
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

func TestTheCodexMCPServerIsPassedThePushChecksReadGrantTarget(t *testing.T) {
	t.Parallel()
	model, err := runtime.ResolveCodexModel("https://models.example/v1", "gpt-5.5")
	if err != nil {
		t.Fatal(err)
	}
	install := runtime.CodexInstall{Binary: "/opt/codex", Bun: "/opt/bun", RoleEntry: "/opt/role.js", Plugin: "/opt/plugins"}
	argv := install.Argv("/opt/legion", "https://models.example/v1", model, "/run/prompt", "/run/token")
	var config string
	for _, arg := range argv {
		if strings.Contains(arg, "[mcp_servers.legion]") {
			config = arg
		}
	}
	_, server, found := strings.Cut(config, "[mcp_servers.legion]")
	if !found {
		t.Fatalf("the Codex launch writes no [mcp_servers.legion] table: %q", argv)
	}
	_, names, found := strings.Cut(server, "env_vars = [")
	if !found {
		t.Fatalf("the [mcp_servers.legion] table names no env_vars: %q", server)
	}
	for _, name := range []string{leakguard.ReadGrantTargetVar, "HTTPS_PROXY"} {
		if !strings.Contains(names, `"`+name+`"`) {
			t.Errorf("the Legion MCP server is not passed %s, so a push it runs under the airlock takes no read grant: %q", name, names)
		}
	}
}
