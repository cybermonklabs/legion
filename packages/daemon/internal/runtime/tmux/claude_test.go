package tmux

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testfifo"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var testClaude = ClaudeLaunch{Binary: "/opt/claude/bin/claude", PluginDir: "/opt/legion/claude-envoy", Bun: "/opt/bun/bin/bun"}

// The inner command of a Claude Code role: the bridge around `claude -p` in stream-json both ways
// (--verbose, which stream-json output requires) re-emitting each user message it takes, its
// thinking summarized so the pane is shown it, every permission granted, only the configured MCP
// server, the claude-envoy plugin and the role's own generated plugins, the session, and
// last `--append-system-prompt-file` on the claim's prompt file, a path, never the prompt's text.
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

// A resumed claim continues the session its recorded transcript names, and only a transcript of the
// claim's own Claude Code directory: a recorded Oh My Pi session is refused by name.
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

// The MCP configuration names the one server, on bun, with its plugin data in the claim's directory.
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

// A fifo or a link at the MCP configuration's path, which the pane can leave there since the
// claim's directory is its own, is replaced by a 0600 regular file holding the configuration, the
// fifo is never opened for writing, and the file a link named is left as it was. Written with
// os.WriteFile, as it was, a fifo holds the spawn waiting for a reader for as long as none comes,
// and a link has the file it names truncated and written.
//
// No clock decides the row. The fifo carries a held reader (testfifo.Plant), so an open of it for
// writing returns at once and is shown to that reader, and the write's answer is waited for with
// no span of its own (testwait.Receive).
func TestWriteClaudeMCPConfigReplacesAFifoOrALinkAtItsPath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// plant puts the shape at path and answers the check, made once the write answered, of
		// what it must leave as it was, or nil.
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

// daemonsOwnConfig stands in for what a file of the daemon's own holds, which a write that
// followed a pane user's symlink would overwrite: the database URL its legion.yaml carries.
const daemonsOwnConfig = "postgres_dsn: postgres://db.internal.example/legion?sslmode=verify-full\n"

// Under a pane user the MCP configuration is written through no symlink the pane could have put
// in its path. `<state_dir>/claude` and the claim's own directory under it are 02770 of the pane
// user's group with no sticky bit, so a pane may rename away `mcp.json`, or the claim directory
// itself, and put a symlink of its own in its place; every launch writes that configuration
// again, and a write that resolved the path through the link would make the daemon's own file
// wherever the pane pointed — a file in the daemon's home, the directory its legion.yaml stands
// in — as the daemon's user. The launch may refuse, but nothing is written where the symlink
// leads. Without a pane user the write is what it always was, and the row above holds it to
// that.
func TestWriteClaudeMCPConfigUnderAPaneUserWritesNowhereASymlinkLeadsTo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// plant puts the pane user's symlink in the `claude` directory and answers the claim's
		// directory as the launch names it, with the check, made once the launch answered, of
		// what the symlink leads to in the daemon's own directory.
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
			// The directory the daemon's legion.yaml stands in: the daemon's alone.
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

// A Claude Code pane carries its claim's directory and Claude Code's scheduled prompts off, beside
// the pairs every pane carries. Nothing on the pane turns its background tasks off: a task that
// finishes wakes a turn of Claude Code's own, which the bridge reports to the daemon.
func TestClaudeEnvironment(t *testing.T) {
	t.Setenv(claudelaunch.IdleTimeoutVariable, "")
	got := strings.Join(claudeEnvironment("/state/claude/c", 309*time.Minute), " ")
	if got != "-e CLAUDE_CONFIG_DIR=/state/claude/c -e CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT=18540000 -e CLAUDE_CODE_DISABLE_CRON=1" {
		t.Errorf("claudeEnvironment = %s", got)
	}
	if strings.Contains(got, "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS") {
		t.Errorf("claudeEnvironment = %s, want no pane pair turning Claude Code's background tasks off", got)
	}
}

// A Claude Code launch resuming a recorded Oh My Pi session is refused before anything is written;
// a fresh one writes its claim's directory and runs the bridge, its prompt flag naming the prompt
// file the launch hands it.
func TestClaudeLauncherLaunch(t *testing.T) {
	t.Parallel()
	spec := testSpec()
	spec.Backend = runtime.BackendClaude
	host := Host{StateDir: t.TempDir(), Legion: "/opt/legion/legion"}
	launcher := NewClaudeLauncher(testClaude)
	spec.ResumeSessionFile = "/state/trees/x/.omp/session.jsonl"
	if _, _, err := launcher.Launch(spec, host, "/state/p.md"); err == nil || !strings.Contains(err.Error(), "the role's backend changed") {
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
	// The launch is shell text, so the path under the test's temporary directory is one shell word.
	if !strings.Contains(inner, " claude-bridge -- ") || !strings.Contains(inner, "--mcp-config "+shellprefix.Word(filepath.Join(configDir, "mcp.json"))) ||
		!strings.Contains(strings.Join(pairs, " "), "CLAUDE_CONFIG_DIR="+configDir) {
		t.Errorf("Launch = %s, %q", inner, pairs)
	}
	if want := " --append-system-prompt-file /state/secrets/c-system-prompt.md"; !strings.HasSuffix(inner, want) {
		t.Errorf("Launch = %s, want it to end %s", inner, want)
	}
	// A role whose spec names its model runs it on the pane's Claude Code.
	spec.Model = "checker-model"
	modelled, _, err := launcher.Launch(spec, host, "/state/secrets/c-system-prompt.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(modelled, " --model checker-model ") {
		t.Errorf("Launch with the model checker-model = %s, want it to hold --model checker-model", modelled)
	}
}

func TestR1ClaudePaneIdleBoundPrecedence(t *testing.T) {
	t.Setenv(claudelaunch.IdleTimeoutVariable, "")
	for _, row := range []struct {
		name     string
		role     claim.Role
		bound    time.Duration
		operator string
		launch   string
		want     string
	}{
		{"short role", claim.RoleTester, 129 * time.Minute, "", "", "7740000"},
		{"long role", claim.RoleImplementer, 309 * time.Minute, "", "", "18540000"},
		{"configured ladder", claim.RoleReviewer, 436 * time.Minute, "", "", "26160000"},
		{"short operator value", claim.RoleImplementer, 309 * time.Minute, "1000", "", "18540000"},
		{"larger operator value", claim.RoleImplementer, 309 * time.Minute, "28800000", "", "28800000"},
		{"short launch value", claim.RoleImplementer, 309 * time.Minute, "", "1000", "18540000"},
		{"larger launch value", claim.RoleImplementer, 309 * time.Minute, "", "28800000", "28800000"},
		{"short later value", claim.RoleImplementer, 309 * time.Minute, "28800000", "1000", "28800000"},
		{"larger later value", claim.RoleImplementer, 309 * time.Minute, "1000", "28800000", "28800000"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newFakeServerRuntimeWith(t, staticCredential, nil, func(opts *Options) {
				opts.Launchers[runtime.BackendClaude] = NewClaudeLauncher(testClaude)
				opts.PaneEnv = map[string]string{"MCP_TOOL_TIMEOUT": "1000"}
				if row.operator != "" {
					opts.PaneEnv[claudelaunch.IdleTimeoutVariable] = row.operator
				}
			})
			spec := f.spec(t, row.role)
			spec.Backend, spec.ClaudeMCPIdleBound = runtime.BackendClaude, row.bound
			if row.launch != "" {
				spec.Env[claudelaunch.IdleTimeoutVariable] = row.launch
			}
			_, pairs := newWindow(t, f, spec)
			var idle []string
			var overall string
			for _, pair := range pairs {
				name, value, _ := strings.Cut(pair, "=")
				if name == claudelaunch.IdleTimeoutVariable {
					idle = append(idle, value)
				}
				if name == "MCP_TOOL_TIMEOUT" {
					overall = value
				}
			}
			if len(idle) != 1 || idle[0] != row.want {
				t.Errorf("effective pane idle settings = %q, want only %s", idle, row.want)
			}
			if overall != "1000" {
				t.Errorf("MCP_TOOL_TIMEOUT = %q, want the operator's unchanged overall timeout", overall)
			}
		})
	}
}
