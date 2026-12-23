package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/programfile"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// legionFixtureDir holds the CLI fixture and its wait bounds. TestMain owns it.
var legionFixtureDir string

func fixturePath(variable string) (string, error) {
	path := os.Getenv(variable)
	if path == "" {
		return "", fmt.Errorf("%s is unset: run //packages/daemon/cmd/legion:legion_test with Bazel or set it to the absolute path of the built fixture", variable)
	}
	root := ""
	if !filepath.IsAbs(path) {
		root = os.Getenv("TEST_SRCDIR")
		if root == "" {
			return "", fmt.Errorf("%s is a relative runfile but TEST_SRCDIR is unset", variable)
		}
	}
	binary, err := testbuild.Runfile(root, path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", variable, err)
	}
	return binary, nil
}

func fixtureExecutable(t testing.TB, variable string) string {
	t.Helper()
	binary, err := fixturePath(variable)
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

var legionFixture = sync.OnceValues(func() (string, error) {
	binary, err := fixturePath("LEGION_TEST_FIXTURE_CLI")
	if err != nil {
		return "", err
	}
	path := filepath.Join(legionFixtureDir, "legion")
	deadline, span, named, err := namedTestBound()
	if err != nil {
		return "", err
	}
	var bounds string
	if named {
		bounds = deadline.Format(time.RFC3339Nano) + "\n" + span.String()
	}
	if err := os.WriteFile(path+".deadline", []byte(bounds), 0o600); err != nil {
		return "", err
	}
	if err := copyFixtureExecutable(binary, path); err != nil {
		return "", err
	}
	return path, nil
})

// Copy into the private directory so os.Executable and any re-exec of the
// command name the same executable and its adjacent wait bounds file.
func copyFixtureExecutable(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	return programfile.Write(to, os.O_EXCL, 0o700, src)
}

func buildLegion(t *testing.T) string {
	t.Helper()
	path, err := legionFixture()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// legionCommands lists the visible commands clitest exercises, including groups.
var legionCommands = [][]string{
	{"version"},
	{"config"}, {"config", "check"}, {"config", "reference"},
	{"start"}, {"stop"}, {"state"}, {"rank-readers"}, {"legions"}, {"status"},
	{"issue"}, {"issue", "status"}, {"issue", "confirm-pod-release"}, {"issue", "pod-release-records"},
	{"restart"},
	{"claims"}, {"claims", "spawn"}, {"claims", "deliver"}, {"claims", "suspend"}, {"claims", "resume"},
	{"claims", "stop"}, {"claims", "retry"}, {"claims", "compact"}, {"claims", "forget-session"},
	{"claims", "release-names"}, {"claims", "close"}, {"claims", "list"},
	{"project"}, {"project", "pause"}, {"project", "release"}, {"project", "resume"}, {"project", "set-p0-bound"}, {"project", "clear-p0-bound"},
	{"sessions"}, {"sessions", "import"},
	{"probe-boot"},
	{"controller"}, {"controller", "start"},
	{"intake"}, {"intake", "replay"}, {"intake", "discard"},
	{"review-read"}, {"review-read", "file"}, {"review-read", "diff"}, {"review-read", "ls"},
	{"merge-history-report"}, {"reopened-report"},
	{"tree-waits"},
	{"working-copy"},
}

// legionHidden lists commands for programs rather than people. The test checks that their
// groups' help and completion omit them.
var legionHidden = [][]string{
	{"worker-shim"}, {"worker-shim", "host"},
	{"launcher"}, {"launcher", "pack-refs"}, {"launcher", "role-init"}, {"launcher", "volume-trim-delete"}, {"launcher", "watchman"}, {"launcher", "workspace-read"},
	{"claude-bridge"}, {"model-token"}, {"probe-image"},
	{"workspace-init"},
	{"workspace-init", "provision"}, {"workspace-init", "cache"},
	{"git-credential"}, {"git"}, {"jj"}, {"gh"},
	{"leak-check"}, {"leak-check", "credentials"}, {"leak-check", "pre-push"}, {"leak-check", "text"},
}

// If this test fails because it is brittle, delete it.
// The built `legion` keeps the rules every command line on cobra keeps (clitest's package
// documentation): help on every command, a usage error that exits 2 and asks the daemon nothing,
// flags read after a positional, and completion scripts each shell reads. Every address legion
// calls points at the recorder, so a typo that reached the daemon would be counted. A command
// only a program runs is offered nowhere: neither its group's help nor its group's completion
// lists it, which clitest reads for visible groups alone.
func TestLegionConformance(t *testing.T) {
	t.Parallel()
	legion := buildLegion(t)
	recorder := clitest.NewRecorder(t)
	env := []string{"LEGION_DAEMON_URL=" + recorder.URL()}
	clitest.Conformance(t, legion, clitest.Case{
		Commands: legionCommands,
		Hidden:   legionHidden,
		Env:      env,
		Server:   recorder,
	})
	t.Run("hidden", func(t *testing.T) {
		// Each group holding a hidden command, with the names of those commands.
		var groups [][]string
		names := map[string][]string{}
		for _, command := range legionHidden {
			if len(command) < 2 {
				continue
			}
			group, key := command[:len(command)-1], strings.Join(command[:len(command)-1], " ")
			if _, seen := names[key]; !seen {
				groups = append(groups, group)
			}
			names[key] = append(names[key], command[len(command)-1])
		}
		for _, group := range groups {
			hidden := names[strings.Join(group, " ")]
			for _, args := range [][]string{slices.Concat(group, []string{"--help"}), slices.Concat([]string{"__complete"}, group, []string{""})} {
				run := exec.CommandContext(testwait.Context(t), legion, args...)
				run.Dir, run.Env = t.TempDir(), append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, env...)
				out, err := run.Output()
				if err != nil {
					t.Errorf("legion %s: %v", strings.Join(args, " "), err)
					continue
				}
				for line := range strings.Lines(string(out)) {
					if fields := strings.Fields(line); len(fields) > 0 && slices.Contains(hidden, fields[0]) {
						t.Errorf("legion %s lists %q, a command only a program runs:\n%s", strings.Join(args, " "), fields[0], out)
					}
				}
			}
		}
		if requests := recorder.Requests(); len(requests) > 0 {
			t.Errorf("help and completion asked the daemon %q", requests)
		}
	})
}

// cobra's own two commands refuse a word they do not know as every other group does, exit 2:
// left as cobra makes them, `legion completion xyz` prints completion's help and exits 0 (the
// command is not runnable), and `legion help nope` prints the root's help and exits 0 (a root
// with an Args of its own resolves any word to itself). A word after a shell is a usage error
// too, where cobra's NoArgs would exit 1. The forms they serve still exit 0.
func TestCobraBuiltinsRefuseAWordTheyDoNotKnow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args   []string
		code   int
		stderr string
	}{
		{[]string{"completion", "xyz"}, 2, `legion completion: unknown command "xyz" for "legion completion"`},
		{[]string{"completion"}, 2, "Usage:\n  legion completion"},
		{[]string{"completion", "bash", "extra"}, 2, `legion completion bash: unexpected argument "extra"`},
		{[]string{"completion", "zsh", "extra"}, 2, `legion completion zsh: unexpected argument "extra"`},
		{[]string{"completion", "fish", "extra"}, 2, `legion completion fish: unexpected argument "extra"`},
		{[]string{"completion", "powershell", "extra"}, 2, `legion completion powershell: unexpected argument "extra"`},
		{[]string{"help", "nope"}, 2, `legion help: unknown help topic "nope"`},
		{[]string{"help", "claims", "frob"}, 2, `legion help: unknown help topic "claims frob"`},
		{[]string{"help"}, 0, ""},
		{[]string{"help", "claims", "spawn"}, 0, ""},
		{[]string{"help", "launcher", "role-init"}, 0, ""},
		{[]string{"completion", "bash"}, 0, ""},
	} {
		code, stdout, stderr := legionRun(t, tc.args...)
		if code != tc.code || !strings.Contains(stderr, tc.stderr) || (code == 0 && (stdout == "" || stderr != "")) {
			t.Errorf("legion %s = %d, stdout %.80q, stderr %q; want %d and stderr holding %q", strings.Join(tc.args, " "), code, stdout, stderr, tc.code, tc.stderr)
		}
	}
}

// If this test fails because it is brittle, delete it.
// A pass-through command hands every word after its name to the program it wraps, unread: a flag
// of git's or gh's is git's or gh's, and cobra parsing it would refuse it or take it away. Each
// case runs the built legion as its runtime's wrapper runs it and reads what the stand-in for the
// real program received.
func TestPassThroughCommandsParseNoFlags(t *testing.T) {
	t.Parallel()
	legion := buildLegion(t)
	t.Run("git", func(t *testing.T) {
		// A tmux pane's git (trailerWrapperDir's shape, around the built binary) runs the next git
		// on PATH, here a script that records its arguments and then runs a real git.
		git := fixturegit.CompiledGit(t)
		bin := trailerWrapperDir(t, legion)
		host := t.TempDir()
		log := filepath.Join(host, "calls")
		writeTrailerScript(t, filepath.Join(host, "git"), trailerLogging(log)+"exec "+shellprefix.Literal(git)+" \"$@\"\n")
		repo := trailerRepo(t, git)
		sh, err := exec.LookPath("sh")
		if err != nil {
			t.Fatal(err)
		}
		env := trailerEnv(t, bin+":"+host+":"+trailerPath(git))
		if code, _, stderr := trailerRun(t, repo, env, "", sh, "-c", "git commit --allow-empty -m x"); code != 0 {
			t.Fatalf("git commit -m x through the pane's git = %d: %s", code, stderr)
		}
		if calls := trailerCalls(t, log); len(calls) != 1 || !slices.Equal(calls[0], []string{"commit", "--allow-empty", "-m", "x"}) {
			t.Fatalf("the host's git received %q, want one run with [commit --allow-empty -m x]", calls)
		}
	})
	t.Run("gh", func(t *testing.T) {
		// A pod's gh (packages/daemon/docker/gh's shape) runs `legion gh`, which runs the real gh
		// (LEGION_GH_PATH), here a stand-in that prints its arguments.
		//
		// The guard's reads of acme/widgets stay on this machine. When the guard's REST read
		// through the stand-in gh fails on its connection, or its bound stops it, the guard reads
		// through curl, and then with ls-remote. The CLI fixture has no curl, and a
		// stand-in git answers the ls-remote. A guard that reads through curl first asks `gh auth
		// git-credential get` for the token, and `legion gh` writes each such request to its call
		// log. So the row reads that the log holds none.
		root, defaultDir := gitCredentialBundle(t)
		help, err := filepath.Abs(ghHelpDir)
		if err != nil {
			t.Fatal(err)
		}
		stub := filepath.Join(t.TempDir(), "gh")
		if err := execfile.Write(stub, []byte(ghStandInPrefix(help)+"printf '%s\\n' \"$*\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		wrappers, state := t.TempDir(), t.TempDir()
		if err := execfile.Write(filepath.Join(wrappers, "gh"), []byte("#!/bin/sh\nexec "+shellprefix.Literal(legion)+" gh \"$@\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		lsRemote := "#!/bin/sh\nfor a; do if [ \"$a\" = ls-remote ]; then printf '%s\\tHEAD\\n' " + strings.Repeat("1", 40) + "; exit 0; fi; done\n" +
			"exec " + shellprefix.Literal(fixturegit.CompiledGit(t)) + " \"$@\"\n"
		if err := execfile.Write(filepath.Join(wrappers, "git"), []byte(lsRemote), 0o700); err != nil {
			t.Fatal(err)
		}
		args := []string{"pr", "view", "1", "--json", "state", "-R", "acme/widgets"}
		cmd := exec.CommandContext(testwait.Context(t), legion, append([]string{"gh"}, args...)...)
		cmd.WaitDelay = commandWaitDelay
		cmd.Dir = t.TempDir()
		cmd.Env = []string{
			"PATH=" + wrappers + ":" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
			"LEGION_GH_PATH=" + stub, "GH_CONFIG_DIR=" + defaultDir, "LEGION_GH_OWNERS_DIR=" + root,
			"PUBLIC_LEAK_CHECK=" + leakguardtest.Write(t, t.TempDir(), ghCheckPasses), "XDG_STATE_HOME=" + state,
		}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("legion gh %q: %v, stderr %s", args, err, stderrOf(err))
		}
		if got, want := string(out), strings.Join(args, " ")+"\n"; got != want {
			t.Fatalf("the real gh received %q, want %q", got, want)
		}
		log := readRecord(t, filepath.Join(state, "legion-gh", "calls.log"))
		if !strings.Contains(log, ` repository="acme/widgets" `) {
			t.Fatalf("legion gh's call log holds no line of the call, so it cannot show a token request either: %q", log)
		}
		for line := range strings.Lines(log) {
			if strings.Contains(line, ` path="auth git-credential" `) {
				t.Fatalf("the CLI fixture's guard asked `gh auth git-credential get` for a token (%q), which it asks for only to read through curl: the fixture has no curl", strings.TrimSpace(line))
			}
		}
	})
}

// stderrOf is what a run that failed printed on stderr, as exec.Cmd.Output keeps it.
func stderrOf(err error) string {
	if exit, ok := err.(*exec.ExitError); ok {
		return string(exit.Stderr)
	}
	return ""
}
