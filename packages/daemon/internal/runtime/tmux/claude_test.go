package tmux

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/modelfake"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testbin"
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
		" --permission-mode bypassPermissions --system-prompt-snapshot off --strict-mcp-config --mcp-config /state/claude/c/mcp.json" +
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

func TestClaudeModelKeyCommandReachesARealTmuxPaneOnLaunchAndResume(t *testing.T) {
	t.Parallel()
	claude := testbin.Claude(t)
	var mu sync.Mutex
	requests := []string{}
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !strings.HasSuffix(req.URL.Path, "/messages") {
			http.NotFound(w, req)
			return
		}
		mu.Lock()
		requests = append(requests, req.Header.Get("X-Api-Key"))
		mu.Unlock()
		modelfake.WriteAnthropicText(w, "stand-in", "done")
	}))
	t.Cleanup(gateway.Close)
	plugin := t.TempDir()
	r := newRig(t, func(o *Options) {
		o.Launchers[runtime.BackendClaude] = NewClaudeLauncher(ClaudeLaunch{Binary: claude, PluginDir: plugin, Bun: "/bin/true"})
	})
	spec := r.spec("LEGION-391", "LEGION-391", claim.RoleImplementer)
	spec.Backend = runtime.BackendClaude
	spec.Model = "stand-in"
	spec.Env["ANTHROPIC_BASE_URL"] = gateway.URL
	spec.Env["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] = "1"
	spec.Env["CLAUDE_CODE_API_KEY_HELPER_TTL_MS"] = "0"
	spec.Env["NO_PROXY"] = "127.0.0.1"
	counter := filepath.Join(t.TempDir(), "calls")
	counterWord := shellprefix.Literal(counter)
	const marker = "synthetic-tmux-model-credential-"
	keyCommand := "n=0\nif [ -f " + counterWord + " ]; then n=$(cat " + counterWord + "); fi\n" +
		"n=$((n+1))\nsleep 1\nprintf '" + marker + "%s\\n' \"$n\"\nprintf '%s\\n' \"$n\" > " + counterWord + "\n"
	spec.Secrets[runtime.ClaudeModelKeyCommandSecret] = keyCommand
	ctx := testwait.Context(t)
	start, err := r.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	verify := func(t *testing.T, loc runtime.Locator, resume bool) {
		t.Helper()
		shim := descendant(t, panePid(t, loc), "legion")
		pointer := procEnviron(t, shim)[runtime.ClaudeModelKeyCommandFileVariable]
		if pointer == "" {
			t.Fatal("the tmux shim did not receive the model key command file pointer")
		}
		raw, err := os.ReadFile(pointer)
		if err != nil || string(raw) != keyCommand {
			t.Fatalf("the tmux pane's private file did not hold the configured helper command: %v", err)
		}
		native := descendant(t, shim, "claude")
		for key, value := range procEnviron(t, native) {
			if key == runtime.ClaudeModelKeyCommandFileVariable || strings.Contains(value, marker) {
				t.Errorf("the native Claude environment contains the file pointer or a credential value")
			}
		}
		argv := procCmdline(native)
		if slices.Contains(argv, "--resume") != resume || !slices.Contains(argv, "--settings") {
			t.Error("the tmux Claude process did not start with the requested session mode and helper settings")
		}
		mu.Lock()
		before := len(requests)
		mu.Unlock()
		conn := r.stream.await(t, spec.Claim)
		promptCtx, cancel := context.WithTimeout(ctx, testwait.Bounded(t, 30*time.Second, 10*time.Second))
		defer cancel()
		seen := map[string]bool{}
		const maxTurns = 8
		for turn := 1; turn <= 2 || turn <= maxTurns && len(seen) < 2; turn++ {
			if err := conn.Prompt(promptCtx, runtime.NewSend(fmt.Sprintf("delivery-%d", turn)), "Say done."); err != nil {
				t.Fatal(err)
			}
			for done := false; !done; {
				select {
				case event := <-conn.events:
					done = event == shimwire.TypePromptResult
				case <-promptCtx.Done():
					t.Fatalf("waiting for the tmux prompt result: %v", promptCtx.Err())
				}
			}
			mu.Lock()
			for _, key := range requests[before:] {
				if !strings.HasPrefix(key, marker) {
					t.Error("a tmux model request used a credential other than the launch helper output")
					continue
				}
				seen[key] = true
			}
			before = len(requests)
			mu.Unlock()
			if turn == 2 && len(seen) == 1 {
				// Claude can use the cached key while its helper refreshes in the background.
				deadline, _ := promptCtx.Deadline()
				testwait.WithinPolling(t, time.Until(deadline), testwait.Poll, "the next helper credential to be emitted", func() bool {
					raw, err := os.ReadFile(counter)
					count := strings.TrimSpace(string(raw))
					return err == nil && count != "" && !seen[marker+count]
				})
			}
		}
		if len(seen) < 2 {
			t.Errorf("tmux sent %d distinct helper credentials, want at least two", len(seen))
		} else {
			t.Logf("tmux sent %d distinct helper credentials", len(seen))
		}
	}
	t.Run("launch", func(t *testing.T) { verify(t, start, false) })
	resumeCtx, cancel := context.WithTimeout(ctx, testwait.Bounded(t, 20*time.Second, 10*time.Second))
	defer cancel()
	if err := r.rt.Stop(resumeCtx, start); err != nil {
		t.Fatalf("stop the Claude pane before resuming: %v", err)
	}
	transcripts, err := filepath.Glob(filepath.Join(ClaudeConfigDir(r.stateDir, spec.Claim), "projects", "*", "*.jsonl"))
	if err != nil || len(transcripts) != 1 {
		t.Fatalf("tmux launch left %d Claude transcripts: %v", len(transcripts), err)
	}
	spec.Generation++
	spec.ResumeSessionFile = transcripts[0]
	r.daemon.mu.Lock()
	registration := r.daemon.claims[spec.BootToken]
	registration.generation = spec.Generation
	r.daemon.claims[spec.BootToken] = registration
	r.daemon.mu.Unlock()
	resumed, err := r.rt.Resume(resumeCtx, &start, spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("resume", func(t *testing.T) { verify(t, resumed, true) })
}
