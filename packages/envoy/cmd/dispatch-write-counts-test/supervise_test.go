package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// startSh starts sh -c script, unsupervised, and kills it at the test's end if it still runs.
func startSh(t *testing.T, script string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("pipe sh's stdout: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sh: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	if strings.Contains(script, "echo ready") {
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err != nil || line != "ready\n" {
			t.Fatalf("sh printed %q, %v before it was ready, want ready", line, err)
		}
	}
	return cmd
}

// awaitExited waits until the process has exited and is not yet waited for: its state in
// /proc/<pid>/stat is Z.
func awaitExited(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	path := fmt.Sprintf("/proc/%d/stat", cmd.Process.Pid)
	testwait.Eventually(t, fmt.Sprintf("process %d to exit before it is waited for", cmd.Process.Pid), func() bool {
		stat, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		_, state, ok := strings.Cut(string(stat), ") ")
		return ok && strings.HasPrefix(state, "Z")
	})
}

// TestStoppingAServerSucceedsOnlyWhereSIGTERMEndedIt stops four processes: one still running that
// SIGTERM kills; one that exited 42 and was waited for before the stop; one that exited 42 and is
// not yet waited for when the stop begins, which SIGTERM still reaches, so the stop finds it either
// running or exited; and one that traps SIGTERM and exits 3. Only the first stop answers nil.
func TestStoppingAServerSucceedsOnlyWhereSIGTERMEndedIt(t *testing.T) {
	t.Parallel()
	t.Run("killed by SIGTERM", func(t *testing.T) {
		t.Parallel()
		s := supervise(startSh(t, "sleep 30"), func() {})
		if err := s.stop(); err != nil {
			t.Fatalf("stopping a running process that SIGTERM ends answered %v, want nil", err)
		}
	})
	t.Run("exited and waited for before the stop", func(t *testing.T) {
		t.Parallel()
		s := supervise(startSh(t, "exit 42"), func() {})
		<-s.done
		if err := s.stop(); err == nil || !strings.Contains(err.Error(), "before the driver stopped it") {
			t.Fatalf("stopping a process that had exited 42 answered %v, want an error that it exited before the stop", err)
		}
	})
	t.Run("exited and not yet waited for", func(t *testing.T) {
		t.Parallel()
		cmd := startSh(t, "exit 42")
		awaitExited(t, cmd)
		if err := supervise(cmd, func() {}).stop(); err == nil || !strings.Contains(err.Error(), "exit status 42") {
			t.Fatalf("stopping a process that had exited 42 unwaited answered %v, want an error naming exit status 42", err)
		}
	})
	t.Run("exits 3 on SIGTERM", func(t *testing.T) {
		t.Parallel()
		s := supervise(startSh(t, `trap 'exit 3' TERM; echo ready; while :; do sleep 0.1; done`), func() {})
		if err := s.stop(); err == nil || !strings.Contains(err.Error(), "exit status 3") {
			t.Fatalf("stopping a process that exits 3 on SIGTERM answered %v, want an error naming exit status 3", err)
		}
	})
}

func TestTheListeningLineIsReadInTheCloudFormAlone(t *testing.T) {
	t.Parallel()
	const cloud = `{"time":"2026-12-18T23:34:38.789902917Z","severity":"INFO","message":"dispatch: listening","addr":"127.0.0.1:17491","since_start_ms":10740}` + "\n"
	for _, row := range []struct {
		what, output string
		want         bool
	}{
		{"the Cloud form's line behind another line", "gc 52 @0.554s 28%\n" + cloud, true},
		{"slog's text line", `time=2026-12-18T17:50:20.860Z level=INFO msg="dispatch: listening" addr=127.0.0.1:17431` + "\n", false},
		{"slog's JSON line", `{"time":"2026-12-18T17:50:20.86Z","level":"INFO","msg":"dispatch: listening","addr":"127.0.0.1:17431"}` + "\n", false},
		{"a longer message", strings.Replace(cloud, "dispatch: listening", "dispatch: listening elsewhere", 1), false},
		{"a line still being written", strings.TrimSuffix(cloud, "\n"), false},
	} {
		if got := saysListening(row.output); got != row.want {
			t.Errorf("%s: saysListening = %t, want %t", row.what, got, row.want)
		}
	}
}
