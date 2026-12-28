package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
	path := filepath.Join(t.TempDir(), "sleep")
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
	parent, want := os.Getpid(), child.Process.Pid
	if got := rigChildRunning(parent, path); got != want {
		t.Errorf("rigChildRunning(%d, %s) = %d, want %d, the child this test started", parent, path, got, want)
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

func rigChildRunning(pid int, path string) int {
	want, err := filepath.Abs(path)
	if err == nil {
		want, err = filepath.EvalSymlinks(want)
	}
	if err != nil {
		return 0
	}
	children, listed := rigListedChildren(pid)
	if !listed {
		children = rigChildrenByParent(pid)
	}
	for _, child := range children {
		if exe, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(child), "exe")); err == nil && exe == want {
			return child
		}
	}
	return 0
}

func rigListedChildren(pid int) (children []int, listed bool) {
	lists, _ := filepath.Glob(filepath.Join("/proc", strconv.Itoa(pid), "task", "*", "children"))
	for _, list := range lists {
		body, err := os.ReadFile(list)
		if err != nil {
			continue
		}
		for _, field := range strings.Fields(string(body)) {
			if child, err := strconv.Atoi(field); err == nil {
				children = append(children, child)
			}
		}
	}
	return children, len(lists) > 0
}

func rigChildrenByParent(pid int) []int {
	entries, _ := os.ReadDir("/proc")
	var children []int
	for _, entry := range entries {
		child, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if status, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "status")); err == nil && parentOf(string(status)) == pid {
			children = append(children, child)
		}
	}
	return children
}

func parentOf(status string) int {
	for _, line := range strings.Split(status, "\n") {
		rest, found := strings.CutPrefix(line, "PPid:")
		if !found {
			continue
		}
		parent, err := strconv.Atoi(strings.TrimSpace(rest))
		if err != nil {
			return 0
		}
		return parent
	}
	return 0
}
