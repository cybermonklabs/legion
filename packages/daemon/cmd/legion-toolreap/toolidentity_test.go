//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// With --tool-identity the reaper sets no_new_privs on itself before it listens, so no process it
// forks can gain a privilege from a set-user-ID file or from file capabilities. The row without
// the flag is the control: that reaper keeps what it was started with. A malformed identity, or
// one that names root, is refused.
func TestAReaperWithAToolUserHasNoNewPrivileges(t *testing.T) {
	if noNewPrivs(t, os.Getpid()) == "1" {
		t.Skip("this test process already has no_new_privs, so the reaper's own setting cannot be seen")
	}
	binary := toolreapBinary(t)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"without a tool user", nil, "0"},
		{"with a tool user", []string{"--tool-identity", "64201:64201:64201,64202"}, "1"},
	} {
		socket := filepath.Join(t.TempDir(), "reap.sock")
		cmd := exec.Command(binary, append([]string{"--socket", socket, "--generation", "1", "--idle", "1m"}, tc.args...)...)
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			_, _ = cmd.Process.Wait()
		})
		testwait.Eventually(t, "the reaper listens", func() bool {
			_, err := os.Stat(socket)
			return err == nil
		})
		if got := noNewPrivs(t, cmd.Process.Pid); got != tc.want {
			t.Errorf("%s: the reaper's NoNewPrivs = %q, want %q", tc.name, got, tc.want)
		}
	}
	for _, bad := range []string{"0:0:", "64201:64201", "x:64201:64201"} {
		out, err := exec.Command(binary, "--socket", filepath.Join(t.TempDir(), "reap.sock"), "--generation", "1", "--tool-identity", bad).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "--tool-identity") {
			t.Errorf("--tool-identity %q: %v, %q; want a refusal naming the flag", bad, err, out)
		}
	}
}

// toolreapBinary is the reaper binary this package builds, from the runfile path the test rule
// names.
func toolreapBinary(t *testing.T) string {
	t.Helper()
	binary := os.Getenv("LEGION_TEST_TOOLREAP")
	if binary == "" {
		t.Skip("LEGION_TEST_TOOLREAP names no reaper binary")
	}
	if filepath.IsAbs(binary) {
		return binary
	}
	path, err := testbuild.Runfile(os.Getenv("TEST_SRCDIR"), binary)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func noNewPrivs(t *testing.T, pid int) string {
	t.Helper()
	status, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "status"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(status), "\n") {
		if value, ok := strings.CutPrefix(line, "NoNewPrivs:"); ok {
			return strings.TrimSpace(value)
		}
	}
	t.Fatalf("process %d reports no NoNewPrivs line", pid)
	return ""
}
