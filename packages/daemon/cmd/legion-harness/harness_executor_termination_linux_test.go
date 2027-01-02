package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A check in a real pod runs this command twice in one container start and reads the pod's status
// afterwards, so it must append in the writer's canonical form, refuse without writing, and need
// nothing but the file. It takes an incarnation only in the 36-character form, so a typing slip
// around a UUID cannot pass for one.
func TestTheExecutorWritesItsTerminationEvidence(t *testing.T) {
	t.Parallel()
	path := writeFile(t, "termination-log", "")
	write := func(args ...string) (int, string) {
		t.Helper()
		code, stdout, stderr := harnessRun(t, append([]string{"executor", "write-termination-evidence"}, args...)...)
		if stdout != "" {
			t.Fatalf("stdout = %q, want nothing", stdout)
		}
		return code, stderr
	}
	first, second := uuid.New(), uuid.New()
	for _, inc := range []uuid.UUID{first, second} {
		if code, stderr := write("--incarnation", strings.ToUpper(inc.String()), "--path", path); code != 0 || stderr != "" {
			t.Fatalf("write %s = %d, stderr %q", inc, code, stderr)
		}
	}
	want := "\n" + first.String() + "\n\n" + second.String() + "\n"
	read := func() string {
		t.Helper()
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	if got := read(); got != want {
		t.Fatalf("the termination message = %q, want %q", got, want)
	}

	inc := uuid.NewString()
	for _, tc := range []struct {
		name string
		args []string
		code int
		says string
	}{
		{"no incarnation", []string{"--path", path}, 2, "is not a UUID"},
		{"not a UUID", []string{"--incarnation", "not-a-uuid", "--path", path}, 2, "is not a UUID"},
		{"the nil UUID", []string{"--incarnation", uuid.Nil.String(), "--path", path}, 2, "is not a UUID"},
		{"a UUID between two other characters", []string{"--incarnation", "x" + inc + "y", "--path", path}, 2, "is not a UUID"},
		{"a UUID in braces", []string{"--incarnation", "{" + inc + "}", "--path", path}, 2, "is not a UUID"},
		{"a UUID URN", []string{"--incarnation", "urn:uuid:" + inc, "--path", path}, 2, "is not a UUID"},
		{"a UUID without hyphens", []string{"--incarnation", strings.ReplaceAll(inc, "-", ""), "--path", path}, 2, "is not a UUID"},
		{"an extra argument", []string{"--incarnation", inc, "--path", path, "extra"}, 2, `unexpected argument "extra"`},
		{"an unknown flag", []string{"--incarnation", inc, "--path", path, "--unknown"}, 2, "unknown flag: --unknown"},
		{"a flag without its value", []string{"--path", path, "--incarnation"}, 2, "flag needs an argument: --incarnation"},
		{"a missing file", []string{"--incarnation", inc, "--path", filepath.Join(t.TempDir(), "termination-log")}, 1, "open the termination message"},
		{"a device", []string{"--incarnation", inc, "--path", os.DevNull}, 1, "not a regular file"},
	} {
		code, stderr := write(tc.args...)
		if code != tc.code || !strings.Contains(stderr, tc.says) {
			t.Errorf("%s: exit %d, stderr %q; want exit %d saying %q", tc.name, code, stderr, tc.code, tc.says)
		}
	}
	if got := read(); got != want {
		t.Fatalf("a refused write changed the termination message to %q", got)
	}
}

// The check in a real pod runs the command beside the executor, where it must need no database,
// configuration file, credential or network. This runs the test binary as the command, from an
// empty directory, with no variable in its environment but the one that makes the binary run
// main, in a test run that starts no services.
func TestTheTerminationEvidenceCommandNeedsOnlyItsFile(t *testing.T) {
	t.Parallel()
	path := writeFile(t, "termination-log", "")
	inc := uuid.New()
	cmd := exec.CommandContext(testwait.Context(t), harnessExecutable(t), "executor", "write-termination-evidence", "--incarnation", inc.String(), "--path", path)
	cmd.Env = []string{testMainEnv + "=1"}
	cmd.Dir = t.TempDir()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil || stdout.Len() != 0 {
		t.Fatalf("the command = %v, stdout %q, stderr %q; want exit 0 and no output", err, stdout.String(), stderr.String())
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(body), "\n"+inc.String()+"\n"; got != want {
		t.Fatalf("the termination message = %q, want %q", got, want)
	}
}
