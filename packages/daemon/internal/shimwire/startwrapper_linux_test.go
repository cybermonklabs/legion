//go:build linux

package shimwire

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// requireNestedUserNamespaces skips a case that runs a nested start wrapper where this machine
// refuses an unprivileged user namespace, and fails it under GITHUB_ACTIONS: the job whose race
// legs run this package turns that restriction off before its tests
// (.github/workflows/ci-job-daemon-go.yaml), so a refusal there is a broken runner, never a green
// job with the proof gone from it.
func requireNestedUserNamespaces(t *testing.T) {
	t.Helper()
	output, err := exec.Command("/usr/bin/unshare", "--user", "--map-current-user", "--", "true").CombinedOutput()
	if err == nil {
		return
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatalf("a nested user namespace: %v: %s", err, output)
	}
	t.Skipf("a nested user namespace: %v: %s", err, output)
}

// nestedRun is one run of a nested start wrapper as a role's shim starts it: the script
// StartScript renders for a microVM pod, its $0 and parameters laid out as the daemon's startArgv
// lays them out, with stdin holding what the shim would write the agent.
type nestedRun struct {
	exit           int
	stdout, stderr string
}

func runNested(t *testing.T, setup, agent []string) nestedRun {
	t.Helper()
	requireNestedUserNamespaces(t)
	argv := append(append([]string{"-c", StartScript("", true), "legion-start", strconv.Itoa(len(setup))}, setup...), agent...)
	cmd := exec.Command("/bin/sh", argv...)
	cmd.Stdin = strings.NewReader("frame\n")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return nestedRun{0, stdout.String(), stderr.String()}
	case errors.As(err, &exit):
		return nestedRun{exit.ExitCode(), stdout.String(), stderr.String()}
	}
	t.Fatalf("run the nested start wrapper: %v", err)
	return nestedRun{}
}

// userRecorder is a command that appends the link of its user namespace, each of its arguments,
// and what it read on stdin to the file at log, one per line, then prints out on stdout: the
// stand-in for the setup command and for Oh My Pi.
func userRecorder(log, out string, args ...string) []string {
	script := `log=$1; out=$2; shift 2; { readlink /proc/self/ns/user; printf 'arg %s\n' "$@"; printf 'stdin %s\n' "$(cat)"; } >>"$log"; echo "$out"`
	return append([]string{"/bin/sh", "-c", script, "recorder", log, out}, args...)
}

func recorded(t *testing.T, path string) []string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return strings.Split(strings.TrimRight(string(body), "\n"), "\n")
}

// A nested start wrapper keeps every rule of the setup command's: it gets every word as the daemon
// handed it (spaces, quotes, `$` and globs unexpanded), nothing on stdin, and its stdout on
// stderr, so the shim's frames reach the agent alone and nothing of the setup enters the frame
// stream the shim reads; the agent then starts with its own argv and stdin. The setup command runs
// in a user namespace of its own, and the agent in the wrapper's, which here is this test's.
func TestANestedStartWrapperRunsItsSetupInAUserNamespaceApartFromTheAgent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	setupLog, agentLog := filepath.Join(dir, "setup.log"), filepath.Join(dir, "agent.log")
	got := runNested(t, userRecorder(setupLog, "setup-stdout", "a b", "it's", "$HOME", "*", "--"),
		userRecorder(agentLog, "agent-stdout", "--mode", "rpc", "$PATH"))
	if got.exit != 0 {
		t.Fatalf("the wrapper exited %d:\n%s", got.exit, got.stderr)
	}
	own, err := os.Readlink("/proc/self/ns/user")
	if err != nil {
		t.Fatal(err)
	}
	setup, agent := recorded(t, setupLog), recorded(t, agentLog)
	if want := []string{"arg a b", "arg it's", "arg $HOME", "arg *", "arg --", "stdin "}; !slices.Equal(setup[1:], want) {
		t.Errorf("the setup command recorded %q, want %q", setup[1:], want)
	}
	if want := []string{"arg --mode", "arg rpc", "arg $PATH", "stdin frame"}; !slices.Equal(agent[1:], want) {
		t.Errorf("the agent recorded %q, want %q", agent[1:], want)
	}
	if agent[0] != own {
		t.Errorf("the agent ran in the user namespace %s, want the wrapper's own, %s", agent[0], own)
	}
	if setup[0] == own {
		t.Errorf("the setup command ran in the wrapper's own user namespace, %s, want one nested under it", own)
	}
	if got.stdout != "agent-stdout\n" {
		t.Errorf("the wrapper's stdout is %q, want the agent's alone", got.stdout)
	}
	if !strings.Contains(got.stderr, "setup-stdout") {
		t.Errorf("the setup command's stdout is not on stderr: %q", got.stderr)
	}
}

// A setup command that fails, or cannot be run at all, ends a nested start wrapper as it ends one
// that is not nested: with the command's status, before the agent starts, and with the command's
// own output and the line saying Oh My Pi was not started on stderr.
func TestANestedStartWrapperWhoseSetupFailsNeverStartsTheAgent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		setup  []string
		exit   int
		output string
	}{
		"a non-zero exit": {[]string{"/bin/sh", "-c", "echo boom >&2; exit 7"}, 7, "boom"},
		"no such command": {[]string{"/nonexistent/legion-setup"}, 127, "/nonexistent/legion-setup"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			agentLog := filepath.Join(t.TempDir(), "agent.log")
			got := runNested(t, tc.setup, userRecorder(agentLog, "agent-stdout"))
			if got.exit != tc.exit {
				t.Errorf("the wrapper exited %d, want %d:\n%s", got.exit, tc.exit, got.stderr)
			}
			if _, err := os.Stat(agentLog); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the agent ran (%v)", err)
			}
			if got.stdout != "" {
				t.Errorf("the wrapper wrote %q to stdout, the shim's frame stream", got.stdout)
			}
			line := fmt.Sprintf("legion setup: runtime.kubernetes.setup exited %d; not starting Oh My Pi", tc.exit)
			if !strings.Contains(got.stderr, tc.output) || !strings.Contains(got.stderr, line) {
				t.Errorf("stderr is %q, want the command's %q and %q", got.stderr, tc.output, line)
			}
		})
	}
}
