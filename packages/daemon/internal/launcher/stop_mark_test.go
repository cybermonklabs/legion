//go:build linux

package launcher

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// markedGeneration starts a generation whose child, on its SIGTERM, records whether the daemon's
// stop mark was in its generation's directory by then, and answers the manager that holds it with
// the directory.
func markedGeneration(t *testing.T) (*manager, string) {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command("/bin/sh", "-c", `trap 'if [ -e "$MARK" ]; then : > "$SAW"; fi; exit 0' TERM; : > "$READY"; while :; do sleep 0.05; done`)
	cmd.Env = []string{"MARK=" + filepath.Join(dir, "stopped-by-daemon"), "SAW=" + filepath.Join(dir, "saw"), "READY=" + filepath.Join(dir, "ready"), "PATH=/usr/bin:/bin"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	active := &child{generation: 1, pid: cmd.Process.Pid, process: cmd.Process, dir: dir, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(active.done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-active.done
	})
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the child never set its SIGTERM trap")
		}
	}
	m := &manager{role: "tester", namespaced: true, requests: map[string]request{}, child: active, cfg: Config{StopGrace: 10 * time.Second}}
	return m, dir
}

// The daemon's stop of a generation marks the generation's directory before its SIGTERM reaches
// role-init, so role-init can tell it from the container's own stop and remove the session's
// working copies after it (stoppedByDaemon); the container's stop leaves no mark.
func TestTheDaemonsStopMarksItsGenerationAndTheContainersDoesNot(t *testing.T) {
	t.Parallel()
	t.Run("the daemon's stop", func(t *testing.T) {
		t.Parallel()
		m, dir := markedGeneration(t)
		if got := m.stop(shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 10000}); !got.OK {
			t.Fatalf("stop = %#v, want OK", got)
		}
		if _, err := os.Stat(filepath.Join(dir, "saw")); err != nil {
			t.Fatalf("the generation's child took its SIGTERM with no daemon's stop mark in %s (%v), want the mark there first", dir, err)
		}
	})
	t.Run("the container's stop", func(t *testing.T) {
		t.Parallel()
		m, dir := markedGeneration(t)
		m.stopActive()
		if _, err := os.Stat(filepath.Join(dir, "stopped-by-daemon")); !os.IsNotExist(err) {
			t.Fatalf("the container's stop left the daemon's stop mark in %s (%v), want none", dir, err)
		}
	})
}
