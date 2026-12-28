package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
)

func TestTheRigFindsTheChildAProcessRunsWithOrWithoutTheKernelsChildrenLists(t *testing.T) {
	t.Parallel()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatalf("find sleep on PATH: %v", err)
	}
	body, err := os.ReadFile(sleep)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	start := func(name string) (string, int) {
		path := filepath.Join(dir, name)
		if err := execfile.Write(path, body, 0o755); err != nil {
			t.Fatal(err)
		}
		child := exec.Command(path, "600")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = child.Process.Kill()
			_ = child.Wait()
		})
		return path, child.Process.Pid
	}
	path, want := start("sleep")
	otherPath, other := start("other-sleep")
	parent := os.Getpid()
	if got := rigChildRunning(parent, path); got != want {
		t.Errorf("rigChildRunning(%d, %s) = %d, want %d, the child this test started", parent, path, got, want)
	}
	if got := rigChildRunning(parent, otherPath); got != other {
		t.Errorf("rigChildRunning(%d, %s) = %d, want %d, the other child this test started", parent, otherPath, got, other)
	}
	if got := rigChildRunning(want, path); got != 0 {
		t.Errorf("rigChildRunning(%d, %s) = %d, want 0: the child this test started runs no child", want, path, got)
	}
	t.Run("by-parent", func(t *testing.T) {
		if got := rigChildrenByParent(parent); !slices.Contains(got, want) {
			t.Errorf("the PPid: lines of /proc/*/status name %v as children of %d, not %d, the child this test started", got, parent, want)
		}
	})
	t.Run("listed-by-the-kernel", func(t *testing.T) {
		got, listed := rigListedChildren(parent)
		if !listed {
			t.Skipf("this kernel has no /proc/%d/task/*/children (CONFIG_PROC_CHILDREN), so no list of it was read", parent)
		}
		if !slices.Contains(got, want) {
			t.Errorf("/proc/%d/task/*/children list %v, not %d, the child this test started", parent, got, want)
		}
	})
}
