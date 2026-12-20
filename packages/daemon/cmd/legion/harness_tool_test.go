package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// `legion harness tool <name>` is the process the executor starts for a file tool call: the
// call's arguments on stdin, the workspace as its working directory, what the model reads on
// stdout, and exit 1 for a refusal, which leaves the file as it was.
func TestHarnessToolRunsAFileToolCallInItsWorkspace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run := func(name, args string) (string, int) {
		t.Helper()
		cmd := exec.Command(legionCopy(t), "harness", "tool", name)
		cmd.Env = append(os.Environ(), testMainEnv+"=1")
		cmd.Dir = dir
		cmd.Stdin = bytes.NewBufferString(args)
		out, err := cmd.Output()
		var exit *exec.ExitError
		switch {
		case err == nil:
			return string(out), 0
		case errors.As(err, &exit):
			return string(out), exit.ExitCode()
		}
		t.Fatalf("legion harness tool %s: %v", name, err)
		return "", 0
	}
	if out, code := run("write", `{"path":"src/a.txt","content":"one\ntwo\n"}`); code != 0 || out != "wrote 8 bytes to src/a.txt\n" {
		t.Fatalf("write: exit %d, %q", code, out)
	}
	if out, code := run("edit", `{"path":"src/a.txt","old_string":"two","new_string":"three"}`); code != 0 || out != "replaced 1 occurrence in src/a.txt\n" {
		t.Errorf("edit: exit %d, %q", code, out)
	}
	if out, code := run("edit", `{"path":"src/a.txt","old_string":"absent","new_string":"x"}`); code != 1 || out == "" {
		t.Errorf("an edit whose old_string is not in the file: exit %d, %q; want exit 1 with the reason", code, out)
	}
	data, err := os.ReadFile(filepath.Join(dir, "src", "a.txt"))
	if err != nil || string(data) != "one\nthree\n" {
		t.Errorf("the file after write, edit and a refused edit: %q, %v; want one, three", data, err)
	}
}
