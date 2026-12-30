package main

import (
	"context"
	"fmt"
	"io"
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
	daemon, err := fixturePath("LEGION_TEST_FIXTURE_DAEMON")
	if err != nil {
		return "", err
	}
	if err := copyFixtureExecutable(daemon, filepath.Join(legionFixtureDir, "legiond")); err != nil {
		return "", err
	}
	return path, nil
})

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

func runDaemon(t *testing.T, ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	t.Helper()
	return runCommandBinary(t, ctx, filepath.Join(filepath.Dir(buildLegion(t)), "legiond"), argv[1:], stdout, stderr)
}

func runCommandBinary(t *testing.T, ctx context.Context, binary string, args []string, stdout, stderr io.Writer) int {
	t.Helper()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	if err == nil {
		return 0
	}
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode()
	}
	t.Fatalf("run %s: %v", binary, err)
	return 1
}

func unshardedTestChildEnv(cmd *exec.Cmd) []string {
	return slices.DeleteFunc(cmd.Environ(), func(entry string) bool {
		switch name, _, _ := strings.Cut(entry, "="); name {
		case "TEST_TOTAL_SHARDS", "TEST_SHARD_INDEX", "TEST_SHARD_STATUS_FILE":
			return true
		}
		return false
	})
}

var legionCommands = [][]string{
	{"version"},
	{"config"}, {"config", "check"}, {"config", "reference"},
	{"start"}, {"stop"}, {"state"}, {"rank-readers"}, {"legions"}, {"status"},
	{"issue"},
	{"restart"},
	{"claims"}, {"claims", "spawn"}, {"claims", "deliver"},
	{"claims", "stop"}, {"claims", "retry"}, {"claims", "compact"},
	{"claims", "release-names"}, {"claims", "close"}, {"claims", "list"},
	{"project"}, {"project", "pause"}, {"project", "release"}, {"project", "resume"}, {"project", "set-p0-bound"}, {"project", "clear-p0-bound"},
	{"project", "reschedule-check"},
	{"sessions"}, {"sessions", "import"},
	{"probe-boot"},
	{"controller"}, {"controller", "start"}, {"controller", "prompt"},
	{"intake"}, {"intake", "replay"}, {"intake", "discard"},
	{"review-read"}, {"review-read", "file"}, {"review-read", "diff"}, {"review-read", "ls"},
	{"reopened-report"},
	{"tree-waits"},
	{"working-copy"},
}

func TestControllerPromptHelpListsBothSelectors(t *testing.T) {
	t.Parallel()
	var stdout, stderr strings.Builder
	code := run(testwait.Context(t), []string{"legion", "help", "controller", "prompt"}, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("legion help controller prompt: exit %d, stderr %q", code, stderr.String())
	}
	for _, option := range []string{"--terminal", "--repository-role"} {
		if !strings.Contains(stdout.String(), option) {
			t.Errorf("legion help controller prompt omitted %q from %q", option, stdout.String())
		}
	}
}

func TestControllerPromptAssemblesLaunchVariants(t *testing.T) {
	t.Parallel()
	binary := buildLegion(t)
	dir := t.TempDir()
	const repositoryText = "Use the repository's board labels."
	for _, mode := range []string{"overlay", "replace"} {
		role := filepath.Join(dir, mode+" role.md")
		if err := os.WriteFile(role, []byte("---\nmode: "+mode+"\n---\n\n"+repositoryText+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name    string
			flags   []string
			want    string
			exclude string
		}{
			{"headless", nil, "Treat a task from the operator as a person's request.", "Treat the operator's typed requests as person requests."},
			{"terminal", []string{"--terminal"}, "Treat the operator's typed requests as person requests.", "Treat a task from the operator as a person's request."},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				args := append([]string{"controller", "prompt", "--repository-role", role}, tc.flags...)
				cmd := exec.CommandContext(testwait.Context(t), binary, args...)
				var stderr strings.Builder
				cmd.Stderr = &stderr
				out, err := cmd.Output()
				if err != nil || stderr.Len() != 0 {
					t.Fatalf("legion %v: %v, stderr %q", args, err, stderr.String())
				}
				prompt := string(out)
				if got := strings.HasPrefix(prompt, "# Controller\n"); got != (mode == "overlay") {
					t.Errorf("%s prompt starts with the built-in controller role = %t", mode, got)
				}
				last := -1
				for _, part := range []string{"## In every role", "## How this controller runs", tc.want, "## Your repository's guidance for this role", repositoryText} {
					at := strings.Index(prompt, part)
					if at <= last {
						t.Fatalf("%s prompt has %q at %d after a part at %d", tc.name, part, at, last)
					}
					last = at
				}
				for _, text := range []string{tc.exclude, "mode: " + mode} {
					if strings.Contains(prompt, text) {
						t.Errorf("%s prompt unexpectedly includes %q", tc.name, text)
					}
				}
			})
		}
	}
}

func TestControllerPromptRefusesInvalidRepositoryRole(t *testing.T) {
	t.Parallel()
	binary := buildLegion(t)
	dir := t.TempDir()
	role := filepath.Join(dir, "controller.md")
	if err := os.WriteFile(role, []byte("---\nmode: unknown\n---\nRepository text.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		want string
	}{
		{filepath.Join(dir, "absent.md"), "read repository role"},
		{role, `the front matter's mode is "unknown"`},
	} {
		var stdout, stderr strings.Builder
		code := runCommandBinary(t, testwait.Context(t), binary, []string{"controller", "prompt", "--repository-role", tc.path}, &stdout, &stderr)
		if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.want) || !strings.Contains(stderr.String(), tc.path) {
			t.Errorf("legion controller prompt --repository-role %q: exit %d, stdout %q, stderr %q; want exit 1, no prompt, and %q", tc.path, code, stdout.String(), stderr.String(), tc.want)
		}
	}
}

var legionHidden = [][]string{
	{"worker-shim"}, {"worker-shim", "host"},
	{"launcher"}, {"launcher", "pack-refs"}, {"launcher", "role-init"}, {"launcher", "volume-trim-delete"}, {"launcher", "watchman"}, {"launcher", "workspace-read"},
	{"claude-bridge"}, {"codex-bridge"}, {"model-token"}, {"probe-image"},
	{"workspace-init"},
	{"workspace-init", "provision"}, {"workspace-init", "cache"},
	{"git-credential"}, {"git"}, {"jj"}, {"gh"},
	{"leak-check"}, {"leak-check", "credentials"}, {"leak-check", "pre-push"}, {"leak-check", "text"},
}

// If this test fails because it is brittle, delete it.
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

func TestIssueStatusFormsAreRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"issue", "status", "DEMO-1", "todo"}, "legion issue: unknown command \"status\" for \"legion issue\"\nRun 'legion issue --help' for usage.\n"},
		{[]string{"status", "DEMO-1", "todo"}, "legion status: name one team (got 2 words)\nRun 'legion status --help' for usage.\n"},
	} {
		code, stdout, stderr := legionRun(t, tc.args...)
		if code != 2 || stdout != "" || stderr != tc.want {
			t.Errorf("legion %s = %d, stdout %q, stderr %q; want 2 and %q", strings.Join(tc.args, " "), code, stdout, stderr, tc.want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestPassThroughCommandsParseNoFlags(t *testing.T) {
	t.Parallel()
	legion := buildLegion(t)
	t.Run("git", func(t *testing.T) {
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

func stderrOf(err error) string {
	if exit, ok := err.(*exec.ExitError); ok {
		return string(exit.Stderr)
	}
	return ""
}
