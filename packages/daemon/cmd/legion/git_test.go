package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/daemon/internal/envlisting"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/workerbin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func trailerLegion(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legion")
	writeTrailerScript(t, path, testMainEnv+"=1 GORACE="+shellprefix.Literal(copyGORACE)+" exec "+shellprefix.Literal(legionCopy(t))+" \"$@\"\n")
	return path
}

func writeTrailerScript(t *testing.T, path, body string) {
	t.Helper()
	if err := execfile.Write(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
}

func trailerEnv(t *testing.T, path string, set ...string) []string {
	t.Helper()
	return append([]string{
		"PATH=" + path,
		"HOME=" + t.TempDir(),
		"TMPDIR=" + t.TempDir(),
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=Legion test", "GIT_AUTHOR_EMAIL=legion-test@example.invalid",
		"GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion-test@example.invalid",
		"GIT_EDITOR=true",
	}, set...)
}

func trailerPath(git string) string {
	return filepath.Dir(git) + ":/usr/bin:/bin"
}

func trailerRun(t *testing.T, dir string, env []string, stdin, name string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return trailerRunInput(t, dir, env, strings.NewReader(stdin), name, args...)
}

func trailerRunInput(t *testing.T, dir string, env []string, stdin io.Reader, name string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	limit := trailerRunLimit(t)
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env, cmd.Stdin = dir, env, stdin
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("%s %q still ran when its limit of %s passed: %s", name, args, limit.Round(time.Millisecond), errb.String())
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), out.String(), errb.String()
	}
	if err != nil {
		t.Fatalf("run %s %q: %v", name, args, err)
	}
	return 0, out.String(), errb.String()
}

func trailerRunLimit(t *testing.T) time.Duration {
	return testwait.Remaining(t)
}

const fifoWriterScript = `cat "/proc/$$/cmdline" > "$0.$$"; : > "$3"; printf "$2" > "$1"; : < "$3"`

func fifoWriterMarker(record string) string { return record + ":fifo-writer" }

func holdsArgument(cmdline []byte, arg string) bool {
	return slices.Contains(strings.Split(string(cmdline), "\x00"), arg)
}

func fifoWriter(t *testing.T, path, text string) string {
	t.Helper()
	record := filepath.Join(t.TempDir(), "fifo-writer-pids")
	marker := fifoWriterMarker(record)
	t.Cleanup(func() { checkFIFOWriters(t, record, marker) })
	fifo, hold := `"`+path+`"`, `"`+path+`.hold"`
	writer := "sh -c " + shellprefix.Literal(fifoWriterScript) + " " + shellprefix.Literal(marker) + " " + fifo + " " + shellprefix.Literal(text) + " " + hold
	return strings.Join([]string{
		"mkfifo " + hold,
		"{ " + writer + " >/dev/null 2>&1 & }",
		"fifo_writer=$!",
		`trap 'status=$?; kill "$fifo_writer" 2>/dev/null; wait "$fifo_writer" 2>/dev/null; exit "$status"' EXIT`,
		`printf '%s\n' "$fifo_writer" >> ` + shellprefix.Literal(record),
		": < " + hold,
	}, " && ")
}

func trailerRepo(t *testing.T, git string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repo")
	if code, _, stderr := trailerRun(t, t.TempDir(), trailerEnv(t, trailerPath(git)), "", git, fixturegit.InitWorkTree(dir, "main")[1:]...); code != 0 {
		t.Fatalf("git init: %s", stderr)
	}
	return dir
}

func trailerMessage(t *testing.T, git, dir string) string {
	t.Helper()
	code, stdout, stderr := trailerRun(t, dir, trailerEnv(t, trailerPath(git)), "", git, "log", "-1", "--format=%B")
	if code != 0 {
		t.Fatalf("git log: %s", stderr)
	}
	return strings.TrimSuffix(stdout, "\n")
}

func trailerCalls(t *testing.T, log string) [][]string {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	for line := range strings.SplitSeq(strings.TrimSuffix(string(data), "\n"), "\n") {
		calls = append(calls, strings.Split(strings.TrimSuffix(line, "\037"), "\037"))
	}
	return calls
}

func trailerLogging(log string) string {
	return "printf '%s\\037' \"$@\" >> " + shellprefix.Literal(log) + "\nprintf '\\n' >> " + shellprefix.Literal(log) + "\n"
}

func trailerWrapperDir(t *testing.T, legion string) string {
	t.Helper()
	bin := t.TempDir()
	writeTrailerScript(t, filepath.Join(bin, "git"), "exec "+shellprefix.Literal(legion)+" git --after "+shellprefix.Literal(bin)+" -- \"$@\"\n")
	return bin
}

func TestGitWrapperAfterRunsTheNextGitOnPathAScriptIncluded(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	legion := trailerLegion(t)
	bin := trailerWrapperDir(t, legion)
	host := t.TempDir()
	log := filepath.Join(host, "calls")
	writeTrailerScript(t, filepath.Join(host, "git"), trailerLogging(log)+"exec "+shellprefix.Literal(git)+" \"$@\"\n")
	path := bin + ":" + host + ":" + trailerPath(git)
	repo := trailerRepo(t, git)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}

	env := trailerEnv(t, path, "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=after-session", "LEGION_ROLE=implementer")
	if code, _, stderr := trailerRun(t, repo, env, "", sh, "-c", "git commit --allow-empty -m one"); code != 0 {
		t.Fatalf("git commit through the pane's git = %d: %s", code, stderr)
	}
	calls := trailerCalls(t, log)
	want := []string{"commit", "--allow-empty", "-m", "one", "--trailer", "Omp-Session: after-session", "--trailer", "Legion-Role: implementer"}
	if len(calls) != 1 || !slices.Equal(calls[0], want) {
		t.Fatalf("the host's git received %q, want one run with %q", calls, want)
	}
	if got, want := trailerMessage(t, git, repo), "one\n\nOmp-Session: after-session\nLegion-Role: implementer\n"; got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}

	env = trailerEnv(t, path, "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=after-session")
	for _, entry := range env {
		if strings.HasPrefix(entry, "LEGION_") {
			t.Fatalf("the environment holds %s", entry)
		}
	}
	if code, _, stderr := trailerRun(t, repo, env, "", sh, "-c", "git status --short"); code != 0 {
		t.Fatalf("git status through the pane's git = %d: %s", code, stderr)
	}
	if code, _, stderr := trailerRun(t, repo, env, "", sh, "-c", "git commit --allow-empty -m two"); code != 0 {
		t.Fatalf("git commit through the pane's git = %d: %s", code, stderr)
	}
	calls = trailerCalls(t, log)[1:]
	want = []string{"commit", "--allow-empty", "-m", "two", "--trailer", "Omp-Session: after-session"}
	if len(calls) != 2 || !slices.Equal(calls[0], []string{"status", "--short"}) || !slices.Equal(calls[1], want) {
		t.Fatalf("the host's git received %q, want [status --short] and %q", calls, want)
	}
	if got, want := trailerMessage(t, git, repo), "two\n\nOmp-Session: after-session\n"; got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}
}

const realGit = `real_git() {
    local IFS=':'
    local dir candidate header seen_self=0 first_above=""
    for dir in $PATH; do
        candidate="$dir/git"
        [[ -f "$candidate" && -x "$candidate" ]] || continue
        if [[ "$candidate" -ef "$0" ]]; then
            seen_self=1
            continue
        fi
        header=""
        IFS= read -r -n 512 -d '' header < "$candidate" || true
        [[ "$header" == *git-worktree-shim* ]] && continue
        if [[ "$seen_self" == 1 ]]; then
            echo "$candidate"
            return
        fi
        [[ -n "$first_above" ]] || first_above="$candidate"
    done
    if [[ "$seen_self" == 0 && -n "$first_above" ]]; then
        echo "$first_above"
        return
    fi
    # A caller that builds its own PATH may leave the real binary off it.
    for candidate in /usr/bin/git /usr/local/bin/git /bin/git; do
        [[ -f "$candidate" && -x "$candidate" ]] || continue
        header=""
        IFS= read -r -n 512 -d '' header < "$candidate" || true
        [[ "$header" == *git-worktree-shim* ]] && continue
        echo "$candidate"
        return
    done
    return 1
}
`

func TestGitWrapperAfterEndsAHostWrapperLoop(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	legion := trailerLegion(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Dir(git)
	paneAround := func(bin, shims string) string { return bin + ":" + shims + ":" + bin + ":" + real }
	hostAround := func(bin, shims string) string { return shims + ":" + bin + ":" + shims + ":" + real }
	for _, tc := range []struct {
		name    string
		path    func(bin, shims string) string
		prepend bool
		runs    int
	}{
		{"the pane's git around the host's", paneAround, false, 1},
		{"the host's git around the pane's", hostAround, false, 2},
		{"the pane's git around a host's that puts an entry in front of PATH", paneAround, true, 1},
		{"a host's git that puts an entry in front of PATH around the pane's", hostAround, true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := trailerWrapperDir(t, legion)
			shims := t.TempDir()
			log := filepath.Join(t.TempDir(), "runs")
			prepend := ""
			if tc.prepend {
				prepend = "PATH=" + shellprefix.Literal(t.TempDir()) + ":\"$PATH\"\nexport PATH\n"
			}
			wrapper := "#!" + bash + "\nset -euo pipefail\nprintf 'run\\n' >> " + shellprefix.Literal(log) + "\n" + prepend + realGit +
				"_real=\"$(real_git)\"\nexec \"$_real\" \"$@\"\n"
			if err := execfile.Write(filepath.Join(shims, "git"), []byte(wrapper), 0o700); err != nil {
				t.Fatal(err)
			}
			repo := trailerRepo(t, git)
			env := trailerEnv(t, tc.path(bin, shims), "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=loop-session", "LEGION_ROLE=implementer")
			if code, _, stderr := trailerRun(t, repo, env, "", sh, "-c", "git commit --allow-empty -m loop"); code != 0 {
				t.Fatalf("git commit = %d: %s", code, stderr)
			}
			runs, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(string(runs), "run\n"); got != tc.runs {
				t.Fatalf("the host's wrapper ran %d times, want %d", got, tc.runs)
			}
			if got, want := trailerMessage(t, git, repo), "loop\n\nOmp-Session: loop-session\nLegion-Role: implementer\n"; got != want {
				t.Fatalf("message = %q, want %q", got, want)
			}
		})
	}

	compiled := fixtureExecutable(t, "LEGION_TEST_FIXTURE_GIT_HOST")
	firstNotSelf := func(log string) string {
		return "#!" + bash + "\nprintf 'run\\n' >> " + shellprefix.Literal(log) + "\n" +
			"IFS=:\nfor dir in $PATH; do\n" +
			"  [[ -n $dir && -f $dir/git && -x $dir/git && ! $dir/git -ef $0 ]] && exec \"$dir/git\" \"$@\"\n" +
			"done\nexit 127\n"
	}
	for _, tc := range []struct {
		name string
		path func(t *testing.T, bin string) (path, log string)
		runs int
		loop bool
	}{
		{"a compiled host's git that runs the first git that is not itself", func(t *testing.T, bin string) (string, string) {
			host := t.TempDir()
			copyExecutable(t, compiled, filepath.Join(host, "git"))
			return bin + ":" + host + ":" + real, filepath.Join(host, "runs")
		}, -1, false},
		{"a host's script on two PATH entries of one directory", func(t *testing.T, bin string) (string, string) {
			dir := t.TempDir()
			host, alias := filepath.Join(dir, "h"), filepath.Join(dir, "hdup")
			if err := os.Mkdir(host, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(host, alias); err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(dir, "runs")
			if err := execfile.Write(filepath.Join(host, "git"), []byte(firstNotSelf(log)), 0o700); err != nil {
				t.Fatal(err)
			}
			return bin + ":" + host + ":" + alias + ":" + real, log
		}, 1, false},
		{"two host scripts and no real git", func(t *testing.T, bin string) (string, string) {
			one, two := t.TempDir(), t.TempDir()
			log := filepath.Join(t.TempDir(), "runs")
			for _, host := range []string{one, two} {
				if err := execfile.Write(filepath.Join(host, "git"), []byte(firstNotSelf(log)), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			return bin + ":" + one + ":" + two, log
		}, 2, true},
		{"a compiled host's git and no real git", func(t *testing.T, bin string) (string, string) {
			host := t.TempDir()
			copyExecutable(t, compiled, filepath.Join(host, "git"))
			return bin + ":" + host, filepath.Join(host, "runs")
		}, -1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := trailerWrapperDir(t, legion)
			path, log := tc.path(t, bin)
			repo := trailerRepo(t, git)
			env := trailerEnv(t, path+":/usr/bin:/bin", "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=loop-session", "LEGION_ROLE=implementer")
			if tc.loop {
				env = trailerEnv(t, path, "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=loop-session", "LEGION_ROLE=implementer")
			}
			code, _, stderr := trailerRun(t, repo, env, "", sh, "-c", "git commit --allow-empty -m loop")
			if tc.loop {
				if want := "legion git: the git programs on PATH after " + bin + " run one another in a loop"; code != 127 || !strings.Contains(stderr, want) {
					t.Fatalf("git commit = %d, stderr %q; want 127 and %q", code, stderr, want)
				}
			} else {
				if code != 0 {
					t.Fatalf("git commit = %d: %s", code, stderr)
				}
				if got, want := trailerMessage(t, git, repo), "loop\n\nOmp-Session: loop-session\nLegion-Role: implementer\n"; got != want {
					t.Fatalf("message = %q, want %q", got, want)
				}
				if _, count, _ := trailerRun(t, repo, trailerEnv(t, trailerPath(git)), "", git, "rev-list", "--count", "HEAD"); count != "1\n" {
					t.Fatalf("the repository holds %q commits, want 1", count)
				}
			}
			if tc.runs >= 0 {
				runs, err := os.ReadFile(log)
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.Count(string(runs), "run\n"); got != tc.runs {
					t.Fatalf("the host's wrapper ran %d times, want %d", got, tc.runs)
				}
			}
		})
	}
}

func installClosingGit(t *testing.T, dir, git string) {
	t.Helper()
	path := filepath.Join(dir, "git")
	copyExecutable(t, fixtureExecutable(t, "LEGION_TEST_FIXTURE_GIT_CLOSER"), path)
	target, err := filepath.Abs(git)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".target", []byte(target), 0o600); err != nil {
		t.Fatal(err)
	}
}

func copyExecutable(t *testing.T, from, to string) {
	t.Helper()
	if err := copyFixtureExecutable(from, to); err != nil {
		t.Fatal(err)
	}
}

func TestGitWrapperAfterClearsAMarkerItDoesNotNeed(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	legion := trailerLegion(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"/nowhere/git", "/nowhere/git:/elsewhere/git", "1:/nowhere/git", "7:/nowhere/git"} {
		t.Run(marker, func(t *testing.T) {
			bin := trailerWrapperDir(t, legion)
			repo := trailerRepo(t, git)
			env := trailerEnv(t, bin+":"+trailerPath(git), "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=marker-session", "LEGION_ROLE=implementer", wrappedGitAt+"="+marker)
			if code, _, stderr := trailerRun(t, repo, env, "", sh, "-c", "git commit --allow-empty -m marker"); code != 0 {
				t.Fatalf("git commit = %d: %s", code, stderr)
			}
			if got, want := trailerMessage(t, git, repo), "marker\n\nOmp-Session: marker-session\nLegion-Role: implementer\n"; got != want {
				t.Fatalf("message = %q, want %q", got, want)
			}
			code, stdout, stderr := trailerRun(t, repo, env, "", sh, "-c", "git -c 'alias.showenv=!env' showenv")
			if code != 0 {
				t.Fatalf("git showenv = %d: %s", code, stderr)
			}
			vars := envlisting.Vars(stdout)
			if want := "0:" + git; vars["DISPATCH_SESSION_ID"] != "marker-session" || vars[wrappedGitAt] != want {
				t.Fatalf("the alias's environment = %q, want DISPATCH_SESSION_ID=marker-session and %s=%s", stdout, wrappedGitAt, want)
			}
		})
	}
}

func TestGitWrapperAfterExecsTheNextGit(t *testing.T) {
	t.Parallel()
	legion := trailerLegion(t)
	bin, host := t.TempDir(), t.TempDir()
	writeTrailerScript(t, filepath.Join(host, "git"), "echo $$\nreadlink /proc/$PPID/exe\n")
	cmd := exec.CommandContext(testwait.Context(t), legion, "git", "--after", bin, "--", "status")
	cmd.WaitDelay = commandWaitDelay
	cmd.Env = trailerEnv(t, bin+":"+host+":/usr/bin:/bin")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatalf("legion git --after: %v: %s", err, errb.String())
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), strconv.Itoa(pid)+"\n"+self+"\n"; got != want {
		t.Fatalf("the next git printed %q, want its pid and its parent's executable %q", got, want)
	}
}

func TestGitWrapperInstallsAPanesTrailers(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	legion := trailerLegion(t)
	host := t.TempDir()
	log := filepath.Join(host, "calls")
	writeTrailerScript(t, filepath.Join(host, "git"), trailerLogging(log)+"exec "+shellprefix.Literal(git)+" \"$@\"\n")
	root := t.TempDir()
	if err := workerbin.Install(root, legion, host+":"+filepath.Dir(git), paneuser.Modes{}); err != nil {
		t.Fatalf("workerbin.Install: %v", err)
	}
	path := workerbin.LauncherDir(root) + ":" + host + ":" + trailerPath(git)
	repo := trailerRepo(t, git)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}

	env := trailerEnv(t, path, "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=pane-session", "LEGION_ROLE=tester")
	if code, _, stderr := trailerRun(t, repo, env, "", sh, "-c", "git commit --allow-empty -m one"); code != 0 {
		t.Fatalf("git commit through the installed git = %d: %s", code, stderr)
	}
	calls := trailerCalls(t, log)
	want := []string{"commit", "--allow-empty", "-m", "one", "--trailer", "Omp-Session: pane-session", "--trailer", "Legion-Role: tester"}
	if len(calls) != 1 || !slices.Equal(calls[0], want) {
		t.Fatalf("the host's git received %q, want one run with %q", calls, want)
	}
	if got, want := trailerMessage(t, git, repo), "one\n\nOmp-Session: pane-session\nLegion-Role: tester\n"; got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}

	env = trailerEnv(t, path, "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=pane-session")
	for _, entry := range env {
		if strings.HasPrefix(entry, "LEGION_") {
			t.Fatalf("the environment holds %s", entry)
		}
	}
	if code, _, stderr := trailerRun(t, repo, env, "", sh, "-c", "git status --short"); code != 0 {
		t.Fatalf("git status through the installed git = %d: %s", code, stderr)
	}
	if calls = trailerCalls(t, log); len(calls) != 2 || !slices.Equal(calls[1], []string{"status", "--short"}) {
		t.Fatalf("the host's git received %q, want the commit and then [status --short]", calls)
	}
}

func TestGitWrapperFindsTheSubcommandThePodsWrapperFinds(t *testing.T) {
	t.Parallel()
	for _, tc := range fixturegit.Subcommands() {
		if got := workspace.GitSubcommand(tc.Args); got != tc.Sub {
			t.Errorf("workspace.GitSubcommand(%q) = %d, want %d", tc.Args, got, tc.Sub)
		}
	}
}

func TestGitWrapperLeavesGitsHelpAndPathWordsAlone(t *testing.T) {
	t.Parallel()
	legion := trailerLegion(t)
	for _, tc := range fixturegit.Subcommands() {
		if tc.Sub >= 0 {
			continue
		}
		args := tc.Args
		for _, form := range []string{"--real", "--after"} {
			dir := t.TempDir()
			log := filepath.Join(dir, "calls")
			writeTrailerScript(t, filepath.Join(dir, "git"), trailerLogging(log))
			bin := t.TempDir()
			value := filepath.Join(dir, "git")
			if form == "--after" {
				value = bin
			}
			env := trailerEnv(t, bin+":"+dir+":/usr/bin:/bin", "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=help-session", "LEGION_ROLE=implementer")
			if code, _, stderr := trailerRun(t, dir, env, "", legion, append([]string{"git", form, value, "--"}, args...)...); code != 0 {
				t.Fatalf("legion git %s -- %q = %d: %s", form, args, code, stderr)
			}
			if calls := trailerCalls(t, log); len(calls) != 1 || !slices.Equal(calls[0], args) {
				t.Errorf("legion git %s -- %q ran git with %q, want one run with the arguments as they came", form, args, calls)
			}
		}
	}
}

func TestGitWrapperHelpPrintsUsage(t *testing.T) {
	t.Parallel()
	for _, help := range []string{"-h", "-help", "--help"} {
		var out, errb bytes.Buffer
		code := run(context.Background(), []string{"legion", "git", help}, &out, &errb)
		if code != 0 || out.Len() != 0 || !strings.HasPrefix(errb.String(), "usage: legion git --") {
			t.Fatalf("legion git %s = %d, stdout %q, stderr %q", help, code, out.String(), errb.String())
		}
	}
}

func TestGitWrapperRefusesAnyOtherForm(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{},
		{"commit", "-m", "x"},
		{"--real", "/usr/bin/git", "commit"},
		{"--real", "", "--", "status"},
		{"--after"},
		{"--real=/usr/bin/git", "--", "status"},
	} {
		var out, errb bytes.Buffer
		if code := run(context.Background(), append([]string{"legion", "git"}, args...), &out, &errb); code != 2 || !strings.Contains(errb.String(), "usage: legion git --real") {
			t.Errorf("legion git %q = %d, stderr %q; want exit 2 and the usage", args, code, errb.String())
		}
	}
}

func TestGitWrapperAfterHandsStandardInputThroughAHostThatClosesDescriptors(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	legion := trailerLegion(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	closer, keeper, compiledCloser := t.TempDir(), t.TempDir(), t.TempDir()
	closing := "#!" + bash + "\n" +
		"for fd in /proc/self/fd/*; do n=${fd##*/}; if [ \"$n\" -gt 2 ] && [ \"$n\" != 255 ]; then eval \"exec $n>&-\"; fi; done\n" +
		"exec " + shellprefix.Literal(git) + " \"$@\"\n"
	if err := execfile.Write(filepath.Join(closer, "git"), []byte(closing), 0o700); err != nil {
		t.Fatal(err)
	}
	writeTrailerScript(t, filepath.Join(keeper, "git"), "exec "+shellprefix.Literal(git)+" \"$@\"\n")
	installClosingGit(t, compiledCloser, git)
	lines := "\nOmp-Session: closer-session\nLegion-Role: implementer\n"
	fifo := func(name, text string) string {
		return `mkfifo "$TMPDIR/` + name + `" && ` + fifoWriter(t, `$TMPDIR/`+name, text) + ` && `
	}
	type row struct {
		name, host, command, stdin string
		commits                    bool
		added                      string
		refusal                    string
		wrapped                    string
	}
	rows := []row{
		{"-F - through a host that closes descriptors", closer, "git commit -q --allow-empty -F -", "msg", true, lines, "", ""},
		{"-F <(printf msg) through a host's script that keeps them", keeper, "git commit -q --allow-empty -F <(printf msg)", "", true, lines, "", ""},
	}
	for _, host := range []struct{ name, dir string }{{"a host's script", closer}, {"a compiled host's git", compiledCloser}} {
		rows = append(rows,
			row{"-F /dev/stdin from a regular file through " + host.name + " that closes descriptors", host.dir,
				`printf msg > "$TMPDIR/msg" && git commit -q --allow-empty -F /dev/stdin < "$TMPDIR/msg"`, "", true, lines, "", ""},
			row{"-F /dev/stdin from a pipe through " + host.name + " that closes descriptors", host.dir,
				"printf msg | git commit -q --allow-empty -F /dev/stdin", "", true, lines, "", ""},
			row{"-t /dev/stdin beside --amend, HEAD's message, through " + host.name + " that closes descriptors", host.dir,
				shellprefix.Literal(git) + ` commit -q --allow-empty -m msg && printf 'msg\n' > "$TMPDIR/template" && ` +
					`git commit -q --allow-empty --amend -t /dev/stdin < "$TMPDIR/template"`,
				"", false, "", "Aborting commit; you did not edit the message.", ""},
			row{"-F <a FIFO> through " + host.name + " that closes descriptors", host.dir,
				fifo("message-fifo", "msg") + `git commit -q --allow-empty -F "$TMPDIR/message-fifo"`, "", true, lines, "", ""},
			row{"-m msg -t <a FIFO> with another text through " + host.name + " that closes descriptors", host.dir,
				fifo("template-fifo", `A template\n`) + `git commit -q --allow-empty -m msg -t "$TMPDIR/template-fifo"`, "", true, lines, "", ""},
			row{"-t <a FIFO> beside --amend, HEAD's message, through " + host.name + " that closes descriptors", host.dir,
				shellprefix.Literal(git) + " commit -q --allow-empty -m msg && " + fifo("amend-fifo", `msg\n`) +
					`git commit -q --allow-empty --amend -t "$TMPDIR/amend-fifo"`,
				"", false, "", "Aborting commit; you did not edit the message.", ""},
			row{"-F <(printf msg) through " + host.name + " that closes descriptors", host.dir,
				"git commit -q --allow-empty -F <(printf msg)", "", false, "", "could not read log file", "msg\n" + lines},
		)
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			outcome := func(path string) (code int, stderr, message string) {
				repo := trailerRepo(t, git)
				env := trailerEnv(t, path, "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=closer-session", "LEGION_ROLE=implementer")
				code, _, stderr = trailerRun(t, repo, env, tc.stdin, bash, "-c", tc.command)
				if head, _, _ := trailerRun(t, repo, trailerEnv(t, trailerPath(git)), "", git, "rev-parse", "-q", "--verify", "HEAD"); head == 0 {
					message = trailerMessage(t, git, repo)
				}
				return code, stderr, message
			}
			aloneCode, aloneErr, alone := outcome(tc.host + ":" + trailerPath(git))
			wrappedCode, wrappedErr, wrapped := outcome(trailerWrapperDir(t, legion) + ":" + tc.host + ":" + trailerPath(git))
			if (aloneCode == 0) != tc.commits {
				t.Fatalf("git alone exited %d (%q); want a commit: %v", aloneCode, aloneErr, tc.commits)
			}
			if tc.commits && alone != "msg\n" {
				t.Fatalf("git alone committed %q, want %q", alone, "msg\n")
			}
			if !tc.commits && !strings.Contains(aloneErr, tc.refusal) {
				t.Fatalf("git alone printed %q, want %q", aloneErr, tc.refusal)
			}
			if tc.wrapped != "" {
				if wrappedCode != 0 || wrapped != tc.wrapped {
					t.Fatalf("through the pane's git: exit %d (%q), HEAD %q; want exit 0 and %q", wrappedCode, wrappedErr, wrapped, tc.wrapped)
				}
				return
			}
			if wrappedCode != aloneCode {
				t.Fatalf("git alone exited %d (%q) and through the pane's git %d (%q); want both alike", aloneCode, aloneErr, wrappedCode, wrappedErr)
			}
			if tc.commits && wrapped != "msg\n"+tc.added {
				t.Fatalf("the pane's git committed %q, want %q", wrapped, "msg\n"+tc.added)
			}
			if !tc.commits && (wrapped != alone || !strings.Contains(wrappedErr, tc.refusal)) {
				t.Fatalf("git alone left HEAD %q and printed %q, the pane's git left %q and printed %q; want the same HEAD and %q from both", alone, aloneErr, wrapped, wrappedErr, tc.refusal)
			}
		})
	}
}

func TestGitWrapperAfterRunsAHostScriptWithNoInterpreterLine(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	legion := trailerLegion(t)
	host := t.TempDir()
	if err := execfile.Write(filepath.Join(host, "git"), []byte("exec "+shellprefix.Literal(git)+" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	repo := trailerRepo(t, git)
	env := trailerEnv(t, trailerWrapperDir(t, legion)+":"+host+":"+trailerPath(git), "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=plain-session", "LEGION_ROLE=implementer")
	if code, _, stderr := trailerRun(t, repo, env, "", sh, "-c", "git status --short && git commit -q --allow-empty -m plain"); code != 0 {
		t.Fatalf("git status and git commit = %d: %s", code, stderr)
	}
	if got, want := trailerMessage(t, git, repo), "plain\n\nOmp-Session: plain-session\nLegion-Role: implementer\n"; got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}
}

func TestGitWrapperEndsOnSIGTERMWhileItReads(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	legion := trailerLegion(t)
	repo := trailerRepo(t, git)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		writer.Close()
		reader.Close()
	})
	if _, err := writer.WriteString("the first line of a message whose end never comes\n"); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(legion, "git", "--real", git, "--", "commit", "--allow-empty", "-F", "-")
	cmd.Dir, cmd.Stdin = repo, reader
	cmd.Env = trailerEnv(t, trailerPath(git), "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=signal-session", "LEGION_ROLE=implementer")
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	var waited error
	go func() {
		waited = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		select {
		case <-exited:
		default:
			_ = cmd.Process.Kill()
			<-exited
		}
	})
	ended := func() bool {
		select {
		case <-exited:
			return true
		default:
			return false
		}
	}
	testwait.Eventually(t, "legion git to read the message's first bytes from its standard input", func() bool {
		return ended() || pipeEmpty(t, reader)
	})
	if ended() {
		t.Fatalf("legion git ended with %v before it read its standard input: %s", waited, errb.String())
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal legion git: %v", err)
	}
	testwait.Receive(t, "legion git to end after SIGTERM while it reads", exited)
	var exit *exec.ExitError
	if !errors.As(waited, &exit) {
		t.Fatalf("legion git ended with %v, want death by SIGTERM: %s", waited, errb.String())
	}
	status, _ := exit.Sys().(syscall.WaitStatus)
	if !(status.Signaled() && status.Signal() == syscall.SIGTERM) && exit.ExitCode() != 128+int(syscall.SIGTERM) {
		t.Fatalf("legion git ended with %v, want death by SIGTERM: %s", waited, errb.String())
	}
	if code, _, _ := trailerRun(t, repo, trailerEnv(t, trailerPath(git)), "", git, "rev-parse", "--verify", "-q", "HEAD"); code == 0 {
		t.Fatal("a commit was made")
	}
}

func pipeEmpty(t *testing.T, reader *os.File) bool {
	t.Helper()
	conn, err := reader.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var ready int
	var pollErr error
	if err := conn.Control(func(fd uintptr) {
		for {
			ready, pollErr = unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 0)
			if !errors.Is(pollErr, unix.EINTR) {
				return
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if pollErr != nil {
		t.Fatalf("poll the pipe's read end: %v", pollErr)
	}
	return ready == 0
}
