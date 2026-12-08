package ghroutetest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestRecordedHelperCleanupKeepsAnUnrelatedProcess(t *testing.T) {
	t.Parallel()
	const seconds, unrelatedSeconds = "86401", "86402"
	unrelated := exec.Command("sleep", unrelatedSeconds)
	exited := startCleanupTestChild(t, unrelated)
	testwait.Eventually(t, "the unrelated child to become sleep "+unrelatedSeconds, func() bool {
		return HelperRunning(unrelated.Process.Pid, unrelatedSeconds)
	})

	gone := exec.Command("sh", "-c", "exit 0")
	testwait.Receive(t, "the gone child to exit and be reaped", startCleanupTestChild(t, gone))

	for _, tc := range []struct {
		name, record        string
		missing, unreadable bool
	}{
		{name: "unrelated live pid", record: strconv.Itoa(unrelated.Process.Pid)},
		{name: "gone pid", record: strconv.Itoa(gone.Process.Pid)},
		{name: "empty record"},
		{name: "missing record", missing: true},
		{name: "unreadable record", unreadable: true},
		{name: "malformed pid", record: "not a pid"},
		{name: "zero pid", record: "0"},
		{name: "negative pid", record: "-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "helper.pid")
			switch {
			case tc.missing:
			case tc.unreadable:
				if err := os.Mkdir(pidFile, 0o700); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.WriteFile(pidFile, []byte(tc.record), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Run("cleanup", func(t *testing.T) {
				KillRecordedHelper(t, pidFile, seconds)
			})

			select {
			case <-exited:
				t.Fatalf("cleanup stopped the unrelated child (pid %d): %v", unrelated.Process.Pid, unrelated.ProcessState)
			default:
			}
			if err := unrelated.Process.Signal(syscall.Signal(0)); err != nil {
				t.Fatalf("unrelated child is not alive after cleanup: %v", err)
			}
			if !HelperRunning(unrelated.Process.Pid, unrelatedSeconds) {
				t.Fatal("unrelated child no longer has its original command line after cleanup")
			}
		})
	}
}

func TestRecordedHelperCleanupStopsItsHeldHelper(t *testing.T) {
	t.Parallel()
	const seconds = "86403"
	pidFile := filepath.Join(t.TempDir(), "helper.pid")
	command := exec.Command("sh", "-c", HoldsStandIn(pidFile, seconds))
	exited := startCleanupTestChild(t, command)
	testwait.Eventually(t, "the stand-in to record its running sleep "+seconds, func() bool {
		pid, running := RecordedHelper(pidFile, seconds)
		return pid == command.Process.Pid && running
	})

	t.Run("cleanup", func(t *testing.T) {
		KillRecordedHelper(t, pidFile, seconds)
	})
	testwait.Receive(t, "the held helper to exit and be reaped after cleanup", exited)
	if command.ProcessState == nil {
		t.Fatal("waiting for the held helper returned no process state")
	}
	if status, ok := command.ProcessState.Sys().(syscall.WaitStatus); !ok || status.Signal() != syscall.SIGKILL {
		t.Errorf("held helper ended with %v; want SIGKILL", command.ProcessState)
	}
	if pid, running := RecordedHelper(pidFile, seconds); pid != command.Process.Pid || running {
		t.Errorf("recorded helper after cleanup = (pid %d, running %v); want (pid %d, running false)", pid, running, command.Process.Pid)
	}
	if HelperRunning(command.Process.Pid, seconds) {
		t.Error("held helper is still running after cleanup")
	}
}

// startCleanupTestChild starts a child and registers kill-and-wait cleanup independently of the
// cleanup under test, so a failed assertion cannot leave a child running or unreaped.
func startCleanupTestChild(t *testing.T, command *exec.Cmd) <-chan struct{} {
	t.Helper()
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = command.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = command.Process.Kill()
		ctx, cancel := testwait.TeardownContext(t)
		defer cancel()
		select {
		case <-exited:
		case <-ctx.Done():
			t.Errorf("child (pid %d) was not reaped after kill: %v", command.Process.Pid, ctx.Err())
		}
	})
	return exited
}
