package tmux

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func ompOnly(invocation string) map[runtime.Backend]Launcher {
	return map[runtime.Backend]Launcher{runtime.BackendOmp: NewOmpLauncher(nil, invocation, invocation)}
}

func TestEachLauncherNamesWhereItsPaneKeepsSessions(t *testing.T) {
	t.Parallel()
	spec := testSpec()
	host := Host{StateDir: "/state"}
	for _, tc := range []struct {
		name    string
		profile map[string]string
		layout  string
		root    string
		want    string
	}{
		{"the default profile under the config root", nil, "", "home", ".omp/agent/sessions"},
		{"a named profile under the config root", map[string]string{"OMP_PROFILE": "legion"}, "", "home", ".omp/profiles/legion/agent/sessions"},
		{"the default profile under an XDG data root", nil, "omp", "data", "omp/sessions"},
		{"a named profile under an XDG data root", map[string]string{"PI_PROFILE": "legion"}, "omp/profiles/legion", "data", "omp/profiles/legion/sessions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dirs := map[string]string{"home": t.TempDir(), "data": t.TempDir()}
			if tc.layout != "" {
				if err := os.MkdirAll(filepath.Join(dirs["data"], tc.layout), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			env := map[string]string{"HOME": dirs["home"], "XDG_DATA_HOME": dirs["data"]}
			maps.Copy(env, tc.profile)
			want := filepath.Join(dirs[tc.root], tc.want)
			if got, err := NewOmpLauncher(nil, "omp", "omp").SessionsDir(spec, host, env, "/state/workspaces/LEGION-43"); err != nil || got != want {
				t.Fatalf("SessionsDir = %q, %v; want %s", got, err, want)
			}
		})
	}
	got, err := NewClaudeLauncher(testClaude).SessionsDir(spec, host, nil, "/state/workspaces/LEGION-43")
	if want := filepath.Join(ClaudeConfigDir("/state", spec.Claim), "projects"); err != nil || got != want {
		t.Errorf("the Claude Code launcher's SessionsDir = %q, %v; want %s", got, err, want)
	}
}

const (
	livePaneOmp = "/opt/legion/legion\x00pane-host\x00launcher\x00--path\x00/state/bin:/usr/bin:/bin\x00--dir\x00/state/workspaces/LEGION-1\x00" +
		"--connect\x00unix:///state/stream.sock\x00--boot-token-file\x00/state/secrets/legion-t1-legion-1-architect\x00" +
		"--\x00/opt/bin/omp\x00--mode\x00rpc\x00" +
		"--append-system-prompt\x00/state/secrets/legion-t1-legion-1-architect-system-prompt.md\x00"
	livePaneClaude = "/opt/legion/legion\x00pane-host\x00launcher\x00--path\x00/state/bin:/usr/bin:/bin\x00--dir\x00/state/workspaces/LEGION-2\x00" +
		"--connect\x00unix:///state/stream.sock\x00--boot-token-file\x00/state/secrets/legion-t1-legion-2-implementer\x00" +
		"--\x00/opt/legion/legion\x00claude-bridge\x00--\x00/opt/claude/bin/claude\x00-p\x00" +
		"--input-format\x00stream-json\x00--output-format\x00stream-json\x00--verbose\x00--replay-user-messages\x00" +
		"--thinking-display\x00summarized\x00--permission-mode\x00bypassPermissions\x00--system-prompt-snapshot\x00off\x00--strict-mcp-config\x00" +
		"--mcp-config\x00/state/claude/legion-t1-legion-2-implementer/mcp.json\x00--plugin-dir\x00/opt/claude-envoy\x00--plugin-dir\x00/opt/claude-envoy/legion/roles/implementer/legion\x00" +
		"--plugin-dir\x00/opt/claude-envoy/legion/roles/implementer/superpowers\x00--plugin-dir\x00/opt/claude-envoy/legion/roles/implementer/compound-engineering\x00" +
		"--session-id\x00a1917bc9-2989-441e-9eef-c65e0d51bfbf\x00" +
		"--append-system-prompt-file\x00/state/secrets/legion-t1-legion-2-implementer-system-prompt.md\x00"
)

func TestLaunchRefusesWhatItsLaunchersCannotRun(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	bin := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	rt, err := New(Options{
		Project: "omp", StateDir: stateDir, StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
		EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
		Environ: []string{"PATH=" + bin, "HOME=" + filepath.Join(stateDir, "home")}, TmuxPath: filepath.Join(bin, "tmux"),
		Executable: func() (string, error) { return "/opt/legion", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	rt.run = func(context.Context, []string) (result, error) { return result{}, errors.New("tmux ran") }
	prompt := filepath.Join(t.TempDir(), "tester.md")
	if err := os.WriteFile(prompt, []byte("tester"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := testSpec()
	spec.Prompt.RolePromptPaths = []string{prompt}

	claude := spec
	claude.Backend = runtime.BackendClaude
	want := "spawn legion-omp-legion-43-tester: its role runs on claude, and the daemon resolved no Claude Code launch (worker_backends)"
	if _, err := rt.Spawn(context.Background(), claude); err == nil || err.Error() != want {
		t.Errorf("Spawn on claude = %v, want %q", err, want)
	}

	resumed := spec
	resumed.ResumeSessionFile = filepath.Join(stateDir, "sessions", "--work--", "2026-10-26T00-00-00-000Z_ses-gone.jsonl")
	want = "resume " + string(resumed.Claim) + ": the recorded session file is missing: no OMP session at " + resumed.ResumeSessionFile +
		", and no other folder of " + filepath.Join(stateDir, "sessions") + " or of the pane's sessions directory " +
		filepath.Join(stateDir, "home", ".omp", "agent", "sessions") + " holds that session"
	if _, err := rt.Resume(context.Background(), nil, resumed); !errors.Is(err, runtime.ErrSessionFileMissing) || err.Error() != want {
		t.Errorf("Resume from a missing session = %v, want %q", err, want)
	}

	unreadable := spec
	unreadable.Prompt.RolePromptPaths = []string{filepath.Join(t.TempDir(), "absent.md")}
	want = "spawn legion-omp-legion-43-tester: prompt file: open " + unreadable.Prompt.RolePromptPaths[0] + ": no such file or directory"
	if _, err := rt.Spawn(context.Background(), unreadable); !errors.Is(err, os.ErrNotExist) || err.Error() != want {
		t.Errorf("Spawn over a missing prompt file = %v, want %q", err, want)
	}
	if entries, _ := os.ReadDir(filepath.Join(stateDir, "secrets")); len(entries) != 0 {
		t.Errorf("a refused launch wrote %d secret files", len(entries))
	}
}

func TestNewRefusesLaunchersItCannotRun(t *testing.T) {
	t.Parallel()
	opts := Options{
		Project: "omp", StateDir: t.TempDir(), StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
		EnvoyURL: "http://127.0.0.1:2", StopGrace: time.Second, ProbeInterval: time.Second,
		Environ: []string{"PATH=/usr/bin:/bin"}, TmuxPath: filepath.Join(t.TempDir(), "tmux"),
		Executable: func() (string, error) { return "/opt/legion", nil },
	}
	if _, err := New(opts); err == nil || err.Error() != "tmux runtime: no launcher" {
		t.Errorf("New with no launcher = %v", err)
	}
	opts.Launchers = map[runtime.Backend]Launcher{"no-such-backend": NewOmpLauncher(nil, "omp", "omp")}
	if _, err := New(opts); err == nil || err.Error() != `tmux runtime: a launcher for "no-such-backend", which the tmux runtime does not launch` {
		t.Errorf("New with an unknown backend's launcher = %v", err)
	}
}
