//go:build linux

package launcher

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// removingGeneration starts a generation whose child, on its SIGTERM, takes removal to end, as
// role-init's removal of the session's copies does after the daemon's stop, writes a file saying
// it finished, and exits. shimEnded says whether role-init has reported the shim's end by then,
// which is when that removal runs. It answers the manager that holds it, with the daemon's stop
// allowed allowance past its grace for that removal, and the file the child writes.
func removingGeneration(t *testing.T, removal, allowance time.Duration, shimEnded bool) (*manager, string) {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command("/bin/sh", "-c", `trap 'sleep "$REMOVAL"; : > "$REMOVED"; exit 0' TERM; : > "$READY"; while :; do sleep 0.05; done`)
	cmd.Env = []string{"REMOVAL=" + strconv.FormatFloat(removal.Seconds(), 'f', -1, 64), "REMOVED=" + filepath.Join(dir, "removed"), "READY=" + filepath.Join(dir, "ready"), "PATH=/usr/bin:/bin"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	active := &child{generation: 1, pid: cmd.Process.Pid, process: cmd.Process, dir: dir, shimEnded: make(chan struct{}), done: make(chan struct{})}
	if shimEnded {
		close(active.shimEnded)
	}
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
	m := &manager{role: "tester", namespaced: true, requests: map[string]request{}, child: active, cfg: Config{StopGrace: 300 * time.Millisecond}, copyRemoval: allowance}
	return m, filepath.Join(dir, "removed")
}

// After the daemon's stop, role-init removes the session's clean copies once the role's shim has
// ended, which takes longer than the stop's grace in a large clone: the launcher waits for it past
// the grace, up to its own allowance (manager.copyRemoval), before it kills the role, so the
// removal finishes. A role whose shim is still there at the grace's end is killed then, since no
// removal has begun; and the container's own stop removes nothing, and its kill comes at the grace.
func TestTheDaemonsStopWaitsPastItsGraceForTheCopiesRemoval(t *testing.T) {
	t.Parallel()
	const removal, allowance = time.Second, 10 * time.Second
	t.Run("the daemon's stop", func(t *testing.T) {
		t.Parallel()
		m, removed := removingGeneration(t, removal, allowance, true)
		if got := m.stop(shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 300}); !got.OK {
			t.Fatalf("stop = %#v, want OK", got)
		}
		if _, err := os.Stat(removed); err != nil {
			t.Fatalf("the removal that takes %s after a stop of grace 300ms did not finish (%v): the launcher killed the role at the grace", removal, err)
		}
	})
	t.Run("the daemon's stop of a role whose shim is still there", func(t *testing.T) {
		t.Parallel()
		m, removed := removingGeneration(t, removal, allowance, false)
		started := time.Now()
		if got := m.stop(shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 300}); !got.OK {
			t.Fatalf("stop = %#v, want OK", got)
		}
		if took := time.Since(started); took > removal {
			t.Fatalf("the stop of a role whose shim had not ended took %s, want its kill at the grace, 300ms", took)
		}
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			t.Fatalf("the child finished a removal its shim had not ended for (%v), want it killed at the grace", err)
		}
	})
	t.Run("the container's stop", func(t *testing.T) {
		t.Parallel()
		m, removed := removingGeneration(t, removal, allowance, true)
		started := time.Now()
		m.stopActive()
		if took := time.Since(started); took > removal {
			t.Fatalf("the container's stop took %s, want its kill at the grace, 300ms: it removes nothing to wait for", took)
		}
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			t.Fatalf("the child finished a removal after the container's stop (%v), want it killed at the grace", err)
		}
	})
}
