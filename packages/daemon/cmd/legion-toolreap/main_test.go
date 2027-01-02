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
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// reap starts the reaper binary for a generation and returns a client of it. The binary is the
// one this package builds, taken from the runfile path the test rule names.
func reap(t *testing.T, dir string, generation int64) (*exec.Cmd, *reaper.Client) {
	t.Helper()
	binary := os.Getenv("LEGION_TEST_TOOLREAP")
	if binary == "" {
		t.Skip("LEGION_TEST_TOOLREAP names no reaper binary")
	}
	if !filepath.IsAbs(binary) {
		path, err := testbuild.Runfile(os.Getenv("TEST_SRCDIR"), binary)
		if err != nil {
			t.Fatal(err)
		}
		binary = path
	}
	socket := filepath.Join(dir, "reap.sock")
	// Bazel's linux-sandbox shows root's directories, such as /usr/bin, as owned by the overflow
	// uid, so the reaper would refuse every program the tests launch. The e2e rig starts its reaper
	// with the same opt-in, which a production executor never gives.
	cmd := exec.Command(binary, "--socket", socket, "--generation", strconv.FormatInt(generation, 10), "--trust-read-only-unmapped")
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_, _ = cmd.Process.Wait()
	})
	var client *reaper.Client
	testwait.Eventually(t, "the reaper answers on its socket", func() bool {
		c, err := reaper.Dial(socket, generation)
		if err != nil {
			return false
		}
		client = c
		return true
	})
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Bind(41, ""); err != nil {
		t.Fatal(err)
	}
	return cmd, client
}

// The reaper outlives the executor that started it: an executor that dies after a start finds its
// child still owned, and still running, when it reconnects.
func TestTheReaperOutlivesItsExecutor(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, first := reap(t, dir, 7)
	id := uuid.New()
	if err := first.Claim(id); err != nil {
		t.Fatal(err)
	}
	child, err := first.Start(id, []string{"/bin/sleep", "300"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(child.PID, syscall.SIGKILL) })
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, err := reaper.Dial(filepath.Join(dir, "reap.sock"), 7)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	held, err := second.Attempts()
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 || held[0].AttemptID != id || !held[0].Live || held[0].Child.PID != child.PID {
		t.Fatalf("after a reconnect the reaper reported %+v; want the one live child %d", held, child.PID)
	}
	if err := syscall.Kill(child.PID, 0); err != nil {
		t.Fatalf("the child the reaper calls live is gone: %v", err)
	}
}

// The reaper refuses a client of another generation, so a stale executor cannot drive the
// children of the generation that replaced it.
func TestTheReaperRefusesAnotherGeneration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	reap(t, dir, 7)
	stale, err := reaper.Dial(filepath.Join(dir, "reap.sock"), 6)
	if err == nil {
		_ = stale.Close()
		t.Fatal("a client of generation 6 reached the reaper of generation 7")
	}
}

// The reaper exits when its last client has gone and it owns no live child, so a session leaves
// no program behind. It stays while a child runs.
func TestTheReaperExitsOnceItsWorkIsDone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cmd, client := reap(t, dir, 7)
	id := uuid.New()
	if err := client.Claim(id); err != nil {
		t.Fatal(err)
	}
	child, err := client.Start(id, []string{"/bin/sleep", "300"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("the reaper exited while it still owned the live child %d: %v", child.PID, err)
	}

	_ = syscall.Kill(child.PID, syscall.SIGKILL)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the reaper exited with %v; want a clean exit", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the reaper did not exit once its child had gone and its client had left")
	}
}

// The reaper reaps the children it starts, so no tool process is left a zombie for the session's
// lifetime.
func TestTheReaperReapsItsChildren(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, client := reap(t, dir, 7)
	id := uuid.New()
	if err := client.Claim(id); err != nil {
		t.Fatal(err)
	}
	child, err := client.Start(id, []string{"/bin/true"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	// A reaped child has no /proc entry at all. A child that exited and was never waited for
	// keeps one, in state Z, so this tells reaping from mere exiting.
	testwait.Eventually(t, "the exited child is reaped, not left a zombie", func() bool {
		stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(child.PID), "stat"))
		if err != nil {
			return true
		}
		fields := strings.Fields(string(stat))
		if len(fields) >= 3 && (fields[2] == "Z" || fields[2] == "X") {
			t.Fatalf("the child %d is a zombie: the reaper never waited for it", child.PID)
		}
		return false
	})
	live, err := client.Live()
	if err != nil {
		t.Fatal(err)
	}
	if live {
		t.Fatal("the reaper reports a live child after the only one exited")
	}
}
