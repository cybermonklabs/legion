package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A child can exit successfully while exec fails to copy its output. Losing that
// output must not turn the Force start command into a successful invocation.
func TestIssueForceStartReturnsAnOutputCopyError(t *testing.T) {
	// Not parallel: it sets PATH for the child the command starts.
	echo, err := exec.LookPath("echo")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(echo, filepath.Join(bin, "dispatch")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	failed := errors.New("the command's output destination closed")
	reader, writer := io.Pipe()
	if err := reader.CloseWithError(failed); err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	command := newIssueForceStartCommand(writer, io.Discard)
	command.SetArgs([]string{"CORE-1"})
	if err := command.ExecuteContext(t.Context()); !errors.Is(err, failed) {
		t.Fatalf("Force start with lost child output = %v, want the output-copy error %v", err, failed)
	}
}
