package tmux

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testfifo"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var testClaude = ClaudeLaunch{Binary: "/opt/claude/bin/claude", PluginDir: "/opt/legion/claude-envoy", Bun: "/opt/bun/bin/bun"}

func TestClaudeInnerCommand(t *testing.T) {
	t.Parallel()
	const promptFile = "/state/secrets/c-system-prompt.md"
	got := claudeInnerCommand("/opt/legion/legion", testClaude, claudelaunch.Args{Role: claim.RoleImplementer,
		MCPConfig: "/state/claude/c/mcp.json", Session: "11111111-2222-4333-8444-555555555555", PromptFile: promptFile})
	want := "/opt/legion/legion claude-bridge -- /opt/claude/bin/claude -p --input-format stream-json --output-format stream-json --verbose" +
		" --replay-user-messages" +
		" --thinking-display summarized" +
		" --permission-mode bypassPermissions --strict-mcp-config --mcp-config /state/claude/c/mcp.json" +
		" --plugin-dir /opt/legion/claude-envoy --plugin-dir /opt/legion/claude-envoy/legion/roles/implementer/legion" +
		" --plugin-dir /opt/legion/claude-envoy/legion/roles/implementer/superpowers" +
		" --plugin-dir /opt/legion/claude-envoy/legion/roles/implementer/compound-engineering" +
		" --session-id 11111111-2222-4333-8444-555555555555" +
		" --append-system-prompt-file /state/secrets/c-system-prompt.md"
	if got != want {
		t.Errorf("fresh:\n%s\nwant\n%s", got, want)
	}
	resumed := claudeInnerCommand("/opt/legion/legion", testClaude, claudelaunch.Args{Role: claim.RoleTester,
		MCPConfig: "/m.json", Session: "11111111-2222-4333-8444-555555555555", Resume: true, PromptFile: "/state dir/p.md"})
	if !strings.Contains(resumed, " --resume 11111111-2222-4333-8444-555555555555 ") || strings.Contains(resumed, "--session-id") ||
		!strings.HasSuffix(resumed, " --append-system-prompt-file '/state dir/p.md'") {
		t.Errorf("resumed: %s", resumed)
	}
}

func TestClaudeResumeSession(t *testing.T) {
	t.Parallel()
	dir := "/state/claude/legion-acme-acme-7-implementer"
	id := "11111111-2222-4333-8444-555555555555"
	got, err := claudelaunch.ResumeSession(dir, filepath.Join(dir, "projects", "-state-workspaces-acme-7", id+".jsonl"))
	if err != nil || got != id {
		t.Errorf("claudelaunch.ResumeSession = %q, %v", got, err)
	}
	for file, want := range map[string]string{
		"/state/trees/x/.omp/2026-10-18T00-00-00Z_" + id + ".jsonl":   "is not a Claude Code transcript",
		filepath.Join(dir, "projects", "p", "sub", id+".jsonl"):       "is not a Claude Code transcript",
		filepath.Join(dir, "projects", "p", "not-a-session.jsonl"):    "is not named for a Claude Code session id",
		filepath.Join(dir, "projects", "p", id+".jsonl.bak"):          "is not named for a Claude Code session id",
		filepath.Join(dir, "projects", "..", "projects", id+".jsonl"): "is not a Claude Code transcript",
	} {
		if _, err := claudelaunch.ResumeSession(dir, file); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("claudelaunch.ResumeSession(%s) = %v, want %q", file, err, want)
		}
	}
}

func TestNewSessionIDIsAVersion4UUID(t *testing.T) {
	t.Parallel()
	uuid := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	seen := map[string]bool{}
	for range 100 {
		id := claudelaunch.NewSessionID()
		if !uuid.MatchString(id) || seen[id] {
			t.Fatalf("newSessionID = %q", id)
		}
		seen[id] = true
	}
}

func TestWriteClaudeMCPConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path, err := writeClaudeMCPConfig(dir, testClaude, paneuser.Modes{})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the configuration's mode: %v, %v", info, err)
	}
	raw, _ := os.ReadFile(path)
	var config struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	server, ok := config.MCPServers[ClaudeMCPServer]
	if len(config.MCPServers) != 1 || !ok || server.Command != testClaude.Bun ||
		len(server.Args) != 1 || server.Args[0] != "/opt/legion/claude-envoy/dist/envoy-channel.js" ||
		server.Env["CLAUDE_PLUGIN_DATA"] != filepath.Join(dir, "envoy-plugin-data") {
		t.Errorf("the MCP configuration is %s", raw)
	}
}

func TestWriteClaudeMCPConfigReplacesAFifoOrALinkAtItsPath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, path string) (kept func(t *testing.T))
	}{
		{"a fifo", func(t *testing.T, path string) func(t *testing.T) {
			fifo := testfifo.Plant(t, path, 0o600)
			return func(t *testing.T) {
				t.Helper()
				if shown := fifo.OpenedForWriting(t); shown != "" {
					t.Errorf("writeClaudeMCPConfig opened the fifo at %s for writing, and the reader held on it was shown %s: it must replace the fifo without opening it", path, shown)
				}
			}
		}},
		{"a link to a file outside the directory", func(t *testing.T, path string) func(t *testing.T) {
			precious := filepath.Join(t.TempDir(), "precious")
			if err := os.WriteFile(precious, []byte("precious\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(precious, path); err != nil {
				t.Fatal(err)
			}
			return func(t *testing.T) {
				t.Helper()
				if body, err := os.ReadFile(precious); err != nil || string(body) != "precious\n" {
					t.Errorf("%s, the file the link named, is %q (%v), want it as it was", precious, body, err)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "mcp.json")
			kept := tc.plant(t, path)
			type answer struct {
				path string
				err  error
			}
			answered := make(chan answer, 1)
			go func() {
				path, err := writeClaudeMCPConfig(dir, testClaude, paneuser.Modes{})
				answered <- answer{path, err}
			}()
			got := testwait.Receive(t, "writeClaudeMCPConfig over "+path, answered)
			if got.err != nil || got.path != path {
				t.Fatalf("writeClaudeMCPConfig over %s = %s, %v, want it replaced", path, got.path, got.err)
			}
			if kept != nil {
				kept(t)
			}
			info, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
				t.Fatalf("%s is %v after writeClaudeMCPConfig, want a regular file of mode 0600", path, info.Mode())
			}
			want, err := claudelaunch.MCPConfig(testClaude.Bun, testClaude.PluginDir, dir)
			if err != nil {
				t.Fatal(err)
			}
			if body, err := os.ReadFile(path); err != nil || string(body) != string(want) {
				t.Fatalf("%s holds %q (%v) after writeClaudeMCPConfig, want %q", path, body, err, want)
			}
		})
	}
}

const daemonsOwnConfig = "postgres_dsn: postgres://db.internal.example/legion?sslmode=verify-full\n"

func TestWriteClaudeMCPConfigUnderAPaneUserWritesNowhereASymlinkLeadsTo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, claude, daemons string) (configDir string, kept func(t *testing.T))
	}{
		{"a symlink at the configuration's own name", func(t *testing.T, claude, daemons string) (string, func(t *testing.T)) {
			configDir := filepath.Join(claude, "legion-acme-7-implementer")
			if err := os.Mkdir(configDir, 0o770); err != nil {
				t.Fatal(err)
			}
			led := filepath.Join(daemons, "legion.yaml")
			if err := os.Symlink(led, filepath.Join(configDir, "mcp.json")); err != nil {
				t.Fatal(err)
			}
			return configDir, func(t *testing.T) {
				t.Helper()
				if body, err := os.ReadFile(led); err != nil || string(body) != daemonsOwnConfig {
					t.Errorf("%s, where the pane user's symlink leads, is %q (%v) after the launch, want it as the daemon left it", led, body, err)
				}
			}
		}},
		{"a symlink at the claim's directory", func(t *testing.T, claude, daemons string) (string, func(t *testing.T)) {
			configDir := filepath.Join(claude, "legion-acme-7-implementer")
			if err := os.Symlink(daemons, configDir); err != nil {
				t.Fatal(err)
			}
			return configDir, func(t *testing.T) {
				t.Helper()
				led := filepath.Join(daemons, "mcp.json")
				if body, err := os.ReadFile(led); err == nil {
					t.Errorf("%s, where the pane user's symlink leads, holds %q after the launch: the daemon wrote its own file in a directory of its own", led, body)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			modes := paneuser.ModesFor(thisAccount(t))
			root := t.TempDir()
			claude := filepath.Join(root, "claude")
			if err := os.Mkdir(claude, 0o770); err != nil {
				t.Fatal(err)
			}
			daemons := filepath.Join(root, "daemons-own")
			if err := os.Mkdir(daemons, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(daemons, "legion.yaml"), []byte(daemonsOwnConfig), 0o600); err != nil {
				t.Fatal(err)
			}
			configDir, kept := tc.plant(t, claude, daemons)

			_, err := writeClaudeMCPConfig(configDir, testClaude, modes)

			if err == nil || !strings.Contains(err.Error(), "is a symlink") {
				t.Errorf("writeClaudeMCPConfig into %s, which a pane user's symlink leads out of, = %v, want it refused as a symlink", configDir, err)
			}
			kept(t)
		})
	}
}

func TestClaudeEnvironment(t *testing.T) {
	t.Parallel()
	got := strings.Join(claudeEnvironment("/state/claude/c"), " ")
	if got != "-e CLAUDE_CONFIG_DIR=/state/claude/c -e CLAUDE_CODE_DISABLE_CRON=1" {
		t.Errorf("claudeEnvironment = %s", got)
	}
	if strings.Contains(got, "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS") {
		t.Errorf("claudeEnvironment = %s, want no pane pair turning Claude Code's background tasks off", got)
	}
}

func TestClaudeLauncherLaunch(t *testing.T) {
	t.Parallel()
	spec := testSpec()
	spec.Backend = runtime.BackendClaude
	host := Host{StateDir: t.TempDir(), Legion: "/opt/legion/legion"}
	launcher := NewClaudeLauncher(testClaude)
	spec.ResumeSessionFile = "/state/trees/x/.omp/session.jsonl"
	if _, _, err := launcher.Launch(spec, host, "/state/p.md"); err == nil || !strings.Contains(err.Error(), spec.ResumeSessionFile) ||
		!strings.Contains(err.Error(), "not a Claude Code transcript under") {
		t.Errorf("an Oh My Pi session: %v", err)
	}
	spec.ResumeSessionFile = ""
	inner, pairs, err := launcher.Launch(spec, host, "/state/secrets/c-system-prompt.md")
	if err != nil {
		t.Fatal(err)
	}
	configDir := ClaudeConfigDir(host.StateDir, spec.Claim)
	if configDir != filepath.Join(host.StateDir, "claude", string(spec.Claim)) {
		t.Errorf("ClaudeConfigDir = %s", configDir)
	}
	if !strings.Contains(inner, " claude-bridge -- ") || !strings.Contains(inner, "--mcp-config "+shellprefix.Word(filepath.Join(configDir, "mcp.json"))) ||
		!strings.Contains(strings.Join(pairs, " "), "CLAUDE_CONFIG_DIR="+configDir) {
		t.Errorf("Launch = %s, %q", inner, pairs)
	}
	if want := " --append-system-prompt-file /state/secrets/c-system-prompt.md"; !strings.HasSuffix(inner, want) {
		t.Errorf("Launch = %s, want it to end %s", inner, want)
	}
	spec.Model = "checker-model"
	modelled, _, err := launcher.Launch(spec, host, "/state/secrets/c-system-prompt.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(modelled, " --model checker-model ") {
		t.Errorf("Launch with the model checker-model = %s, want it to hold --model checker-model", modelled)
	}
}

func TestClaudeLauncherWritesTheSameSettingsFreshAndResumed(t *testing.T) {
	t.Parallel()
	launch := testClaude
	launch.Settings = claudelaunch.Settings{APIKeyCommand: "cat /run/model-key", PermissionMode: "bypassPermissions"}
	want := map[string]any{
		"apiKeyHelper": "cat /run/model-key",
		"permissions":  map[string]any{"defaultMode": "bypassPermissions"},
		"env":          map[string]any{"CLAUDE_CODE_MAX_MCP_DESCRIPTION_LENGTH": "65536"},
	}
	for _, tc := range []struct {
		name  string
		modes paneuser.Modes
		perm  os.FileMode
	}{
		{"the daemon's own user", paneuser.Modes{}, 0o600},
		{"a pane user", paneuser.ModesFor(thisAccount(t)), 0o640},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := testSpec()
			spec.Backend = runtime.BackendClaude
			host := Host{StateDir: t.TempDir(), Legion: "/opt/legion/legion", Modes: tc.modes}
			configDir := ClaudeConfigDir(host.StateDir, spec.Claim)
			path := filepath.Join(configDir, "settings.json")
			for _, resume := range []string{"", filepath.Join(configDir, "projects", "-w", "9f1c2d3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f.jsonl")} {
				spec.ResumeSessionFile = resume
				if _, _, err := NewClaudeLauncher(launch).Launch(spec, host, "/state/p.md"); err != nil {
					t.Fatal(err)
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("a launch resuming %q wrote no settings: %v", resume, err)
				}
				var got map[string]any
				if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("a launch resuming %q wrote the settings %s (%v), want %v", resume, raw, err, want)
				}
				if info, err := os.Stat(path); err != nil || info.Mode().Perm() != tc.perm {
					t.Errorf("the settings' mode is %v (%v), want %v", info, err, tc.perm)
				}
				if err := os.WriteFile(path, []byte(`{"model":"written by hand"}`), tc.perm); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
