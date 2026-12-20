//go:build linux

package procgroup

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestHoldExitLeavesTheExitedChildUnreaped: HoldExit returns once the child has exited and leaves
// it a zombie, which its parent's wait then reaps with the child's own exit status. Control: once
// that wait has reaped it, HoldExit has nothing to hold and answers false.
func TestHoldExitLeavesTheExitedChildUnreaped(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("sh", "-c", "exit 7")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	if !HoldExit(pid) {
		_ = cmd.Wait()
		t.Fatalf("HoldExit(%d) held nothing", pid)
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		_ = cmd.Wait()
		t.Fatalf("the held child %d has no /proc entry, so it was reaped: %v", pid, err)
	}
	// The state follows the command name's closing parenthesis and a space.
	text := string(stat)
	if i := strings.LastIndexByte(text, ')'); i < 0 || i+2 >= len(text) || text[i+2] != 'Z' {
		_ = cmd.Wait()
		t.Fatalf("the held child %d is not a zombie: %s", pid, text)
	}
	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("the parent's wait after HoldExit = %v; want the child's own exit status 7", err)
	}
	if HoldExit(pid) {
		t.Fatalf("HoldExit(%d) held a child its parent's wait had reaped", pid)
	}
}
