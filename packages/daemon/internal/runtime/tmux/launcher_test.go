package tmux

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// ompOnly is an omp-only daemon's launchers: Oh My Pi on the invocation given, no prefix.
func ompOnly(invocation string) map[runtime.Backend]Launcher {
	return map[runtime.Backend]Launcher{runtime.BackendOmp: NewOmpLauncher(nil, invocation)}
}

// The Oh My Pi launcher's command is innerCommand's, byte for byte (TestInnerCommand pins those
// bytes), on the prompt file the launch hands it. A fresh pane carries no pairs of its own; a
// resumed one carries exactly OMP_SESSION_EXCLUSIVE=1, which holds its Oh My Pi to the session it
// resumes.
func TestOmpLauncherLaunchIsInnerCommand(t *testing.T) {
	spec := testSpec()
	const promptFile = "/state/secrets/legion-omp-legion-43-tester-system-prompt.md"
	prefix := []string{"env", "K=v", "--"}
	for resume, wantPairs := range map[string][]string{
		"":                              nil,
		"/state/trees/x/.omp/s 1.jsonl": {"-e", "OMP_SESSION_EXCLUSIVE=1"},
	} {
		spec.ResumeSessionFile = resume
		inner, pairs, err := NewOmpLauncher(prefix, "/opt/oh-my-pi/18.0.3/omp").Launch(spec, Host{StateDir: "/state", Legion: "/opt/legion"}, promptFile)
		if err != nil {
			t.Fatalf("Launch(resume %q) = %v", resume, err)
		}
		if !slices.Equal(pairs, wantPairs) {
			t.Errorf("Launch(resume %q) carries the pairs %q, want %q", resume, pairs, wantPairs)
		}
		if want := innerCommand(prefix, "/opt/oh-my-pi/18.0.3/omp", runtime.SpawnSpec{ResumeSessionFile: resume}, promptFile); inner != want {
			t.Errorf("Launch(resume %q) = %q, want %q", resume, inner, want)
		}
	}
}

// A resumed reviewer is checked against its configured invocation before a pane opens. The help
// endpoint is the capability boundary: the old and current fork revisions share version text, but
// only the current one advertises --resume-in-cwd. A non-reviewer resume and a fresh reviewer do
// not need the capability and remain valid against the old endpoint.
func TestOmpLauncherChecksResumeInCWDOnlyForAResumedReviewer(t *testing.T) {
	endpoint := func(t *testing.T, supported bool) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "omp")
		help := "FLAGS\n"
		if supported {
			help += "      --resume-in-cwd  Resume in the current working directory\n"
		}
		script := "#!/bin/sh\ncase \"$*\" in\n--help) printf '%s' '" + help + "' ;;\n*) echo \"unexpected: $*\" >&2; exit 64 ;;\nesac\n"
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, testCase := range []struct {
		name      string
		role      claim.Role
		resume    string
		supported bool
		want      string
	}{
		{"a supported reviewer resume", claim.RoleReviewer, "/state/sessions/review.jsonl", true, ""},
		{"an unsupported reviewer resume", claim.RoleReviewer, "/state/sessions/review.jsonl", false, "does not advertise --resume-in-cwd"},
		{"a non-reviewer resume on the old endpoint", claim.RoleTester, "/state/sessions/test.jsonl", false, ""},
		{"a fresh reviewer on the old endpoint", claim.RoleReviewer, "", false, ""},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			checker, ok := NewOmpLauncher(nil, shellprefix.Word(endpoint(t, testCase.supported))).(reviewerResumeChecker)
			if !ok {
				t.Fatal("NewOmpLauncher does not expose a reviewer resume check")
			}
			err := checker.checkReviewerResume(context.Background(), runtime.SpawnSpec{Role: testCase.role, ResumeSessionFile: testCase.resume},
				map[string]string{"PATH": os.Getenv("PATH")}, t.TempDir())
			if testCase.want == "" {
				if err != nil {
					t.Fatalf("checkReviewerResume = %v, want a pass", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("checkReviewerResume = %v, want a refusal naming %q", err, testCase.want)
			}
		})
	}
}

// The Oh My Pi launcher passes the model its spec names: a role of the deployment whose settings
// give a model runs it, not the profile's @default.
func TestTheOmpLauncherNamesTheSpecsModel(t *testing.T) {
	spec := testSpec()
	spec.Model = "checker-model"
	inner, _, err := NewOmpLauncher(nil, "/opt/oh-my-pi/18.0.3/omp").Launch(spec, Host{StateDir: "/state", Legion: "/opt/legion"}, "/state/secrets/p-system-prompt.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(inner, " --model checker-model") || strings.Contains(inner, "@default") {
		t.Errorf("the launch's command = %q, want it to hold %q and no @default", inner, " --model checker-model")
	}
}

// A pane's Oh My Pi keeps its sessions in its agent directory's `sessions` under the config root —
// the named profile's under `.omp/profiles` — unless an XDG data root already holds the profile,
// which flattens the `agent/` prefix (getSessionsDir); a Claude Code pane keeps its transcripts in
// its claim's own projects directory.
func TestEachLauncherNamesWhereItsPaneKeepsSessions(t *testing.T) {
	spec := testSpec()
	host := Host{StateDir: "/state", Legion: "/opt/legion"}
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
			if got, err := NewOmpLauncher(nil, "omp").SessionsDir(spec, host, env, "/state/workspaces/LEGION-43"); err != nil || got != want {
				t.Fatalf("SessionsDir = %q, %v; want %s", got, err, want)
			}
		})
	}
	got, err := NewClaudeLauncher(testClaude).SessionsDir(spec, host, nil, "/state/workspaces/LEGION-43")
	if want := filepath.Join(ClaudeConfigDir("/state", spec.Claim), "projects"); err != nil || got != want {
		t.Errorf("the Claude Code launcher's SessionsDir = %q, %v; want %s", got, err, want)
	}
}

// The live pane's root process, as /proc/<pane pid>/cmdline holds it on a real tmux server: `sh -c`
// on the pane's whole shell command, with the shim's inner command spliced in. The harness itself
// is a descendant, never the pane's pid. Every pane's command holds "omp", if only in
// `--append-system-prompt`; a Claude Code pane's alone holds ` claude-bridge -- ` (its Marker).
const (
	livePaneOmp = "/bin/sh\x00-c\x00tmux set-option -w -t \"$TMUX_PANE\" @legion_owner legion-t1 && export PATH=/state/bin:/usr/bin:/bin && " +
		"cd /state/workspaces/LEGION-1 && /opt/legion/legion worker-shim --connect unix:///state/stream.sock " +
		"--boot-token-file /state/secrets/legion-t1-legion-1-architect -- /opt/bin/omp --mode rpc " +
		"--append-system-prompt /state/secrets/legion-t1-legion-1-architect-system-prompt.md\x00"
	livePaneClaude = "/bin/sh\x00-c\x00tmux set-option -w -t \"$TMUX_PANE\" @legion_owner legion-t1 && export PATH=/state/bin:/usr/bin:/bin && " +
		"cd /state/workspaces/LEGION-2 && /opt/legion/legion worker-shim --connect unix:///state/stream.sock " +
		"--boot-token-file /state/secrets/legion-t1-legion-2-implementer -- /opt/legion/legion claude-bridge -- /opt/claude/bin/claude -p " +
		"--input-format stream-json --output-format stream-json --verbose --replay-user-messages " +
		"--thinking-display summarized --permission-mode bypassPermissions --strict-mcp-config " +
		"--mcp-config /state/claude/legion-t1-legion-2-implementer/mcp.json --plugin-dir /opt/claude-envoy --plugin-dir /opt/claude-envoy/legion " +
		"--session-id a1917bc9-2989-441e-9eef-c65e0d51bfbf " +
		"--append-system-prompt-file /state/secrets/legion-t1-legion-2-implementer-system-prompt.md\x00"
)

// verifyPane's command-line tier accepts a pane holding the marker of a harness the daemon launches,
// and nothing else. An omp-only daemon accepts exactly what `strings.Contains(cmdline, "omp")`
// accepts, as it always has; a daemon with Claude Code's launcher beside it accepts a Claude Code
// pane too, and a process that merely names claude-bridge is still no agent.
func TestRunsAgentAcceptsTheConfiguredHarnessesMarkers(t *testing.T) {
	runsAgent := func(launchers map[runtime.Backend]Launcher, cmdline string) bool {
		markers, _ := agentMarkers(launchers)
		r := &Runtime{markers: markers, readProc: func(string) ([]byte, error) { return []byte(cmdline), nil }}
		got, err := r.runsAgent(1)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	cmdlines := []string{
		livePaneOmp, livePaneClaude,
		"/usr/bin/unrelated-claude-bridge\x00300\x00", "/usr/bin/unrelated-omp\x00300\x00",
		"/bin/sh\x00-c\x00sleep 300\x00", "/bin/sh\x00-c\x00exec /opt/legion/legion worker-shim -- /opt/bin/agent\x00",
	}
	for _, cmdline := range cmdlines {
		if got, main := runsAgent(ompOnly("omp"), cmdline), strings.Contains(cmdline, "omp"); got != main {
			t.Errorf("omp-only runsAgent(%q) = %v, main's = %v", cmdline, got, main)
		}
	}
	both := map[runtime.Backend]Launcher{runtime.BackendOmp: NewOmpLauncher(nil, "omp"), runtime.BackendClaude: NewClaudeLauncher(testClaude)}
	claudeOnly := map[runtime.Backend]Launcher{runtime.BackendClaude: NewClaudeLauncher(testClaude)}
	for _, tc := range []struct {
		name      string
		launchers map[runtime.Backend]Launcher
		cmdline   string
		want      bool
	}{
		{"both, an Oh My Pi pane", both, livePaneOmp, true},
		{"both, a Claude Code pane", both, livePaneClaude, true},
		{"Claude Code's launcher alone, a Claude Code pane", claudeOnly, livePaneClaude, true},
		{"Claude Code's launcher alone, an Oh My Pi pane", claudeOnly, livePaneOmp, false},
		{"Claude Code's launcher alone, a process naming claude-bridge", claudeOnly, "/usr/bin/unrelated-claude-bridge\x00300\x00", false},
		{"both, a bystander", both, "/bin/sh\x00-c\x00sleep 300\x00", false},
	} {
		if got := runsAgent(tc.launchers, tc.cmdline); got != tc.want {
			t.Errorf("%s: runsAgent = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// What a pane that verifies as no agent is said not to run: every configured harness, by name.
func TestAgentMarkersNameEveryConfiguredHarness(t *testing.T) {
	markers, agents := agentMarkers(ompOnly("omp"))
	if strings.Join(markers, ",") != "omp" || agents != "OMP" {
		t.Errorf("omp-only = %q, %q", markers, agents)
	}
	markers, agents = agentMarkers(map[runtime.Backend]Launcher{runtime.BackendOmp: NewOmpLauncher(nil, "omp"), runtime.BackendClaude: NewClaudeLauncher(testClaude)})
	if strings.Join(markers, ",") != " claude-bridge -- ,omp" || agents != "Claude Code or OMP" {
		t.Errorf("both = %q, %q", markers, agents)
	}
}

// A launch whose backend the daemon resolved no launcher for is refused naming it, before any
// file is written or tmux is run, and, with `take_over` unset as this runtime has it, a resume of
// a session found nowhere is the refusal to start fresh, naming the harness it
// was recorded for and every sessions directory searched. A launch whose prompt file cannot be
// read is refused there too, before anything is written.
func TestLaunchRefusesWhatItsLaunchersCannotRun(t *testing.T) {
	stateDir := t.TempDir()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	rt, err := New(Options{
		Project: "omp", StateDir: stateDir, StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
		EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
		AdoptTimeout: time.Second, Conns: fake.NewConns(), Environ: []string{"PATH=" + bin, "HOME=" + filepath.Join(stateDir, "home")},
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

// New refuses a runtime with no launcher, and one handed a launcher for a backend the tmux runtime
// does not launch.
func TestNewRefusesLaunchersItCannotRun(t *testing.T) {
	opts := Options{
		Project: "omp", StateDir: t.TempDir(), StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
		EnvoyURL: "http://127.0.0.1:2", StopGrace: time.Second, ProbeInterval: time.Second,
		AdoptTimeout: time.Second, Conns: fake.NewConns(), Environ: []string{"PATH=/usr/bin:/bin"},
		Executable: func() (string, error) { return "/opt/legion", nil },
	}
	if _, err := New(opts); err == nil || err.Error() != "tmux runtime: no launcher" {
		t.Errorf("New with no launcher = %v", err)
	}
	opts.Launchers = map[runtime.Backend]Launcher{"codex": NewOmpLauncher(nil, "omp")}
	if _, err := New(opts); err == nil || err.Error() != `tmux runtime: a launcher for "codex", which the tmux runtime does not launch` {
		t.Errorf("New with an unknown backend's launcher = %v", err)
	}
}
