package cgroupprobe

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
)

// swapRealCgroupLeaf proves the pinned instance survives a real replacement at its own path: the
// original cgroup is renamed within this test's private subtree and a second, distinct cgroup is
// created at the path the instance was pinned by. Check must pass before the swap and refuse
// after it, and the swap must leave the original cgroup and its process untouched, reached
// through the pinned descriptor rather than the path.
func swapRealCgroupLeaf(t *testing.T) {
	t.Helper()
	const root = "/sys/fs/cgroup"
	var fs unix.Statfs_t
	if err := unix.Statfs(root, &fs); err != nil || fs.Type != unix.CGROUP2_SUPER_MAGIC {
		t.Fatalf("need cgroup v2 at %s: type=%#x error=%v", root, fs.Type, err)
	}
	subtree, err := os.MkdirTemp(root, "legion-swap-")
	if err != nil {
		t.Fatalf("create the test's own cgroup subtree: %v", err)
	}
	original := filepath.Join(subtree, "original")
	moved := filepath.Join(subtree, "moved")
	if err := os.Mkdir(original, 0o755); err != nil {
		t.Fatalf("create the original cgroup: %v", err)
	}
	t.Cleanup(func() {
		for _, path := range []string{original, moved} {
			_ = os.WriteFile(filepath.Join(path, "cgroup.kill"), []byte("1"), 0)
			_ = os.Remove(path)
		}
		_ = os.Remove(subtree)
	})

	pinned, err := reaper.Pin(original)
	if err != nil {
		t.Fatalf("Pin refused a real cgroup leaf: %v", err)
	}
	t.Cleanup(func() { _ = pinned.Close() })
	if err := pinned.Check(); err != nil {
		t.Fatalf("Check refused the leaf before any replacement: %v", err)
	}

	inside := exec.Command("/bin/sleep", "300")
	inside.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: pinned.FD()}
	if err := inside.Start(); err != nil {
		t.Fatalf("clone into the pinned leaf: %v", err)
	}
	t.Cleanup(func() { _ = inside.Process.Kill(); _ = inside.Wait() })
	if empty, err := pinned.Empty(); err != nil || empty {
		t.Fatalf("the pinned leaf read empty=%v, %v before the swap; want populated", empty, err)
	}
	if err := pinned.Check(); err != nil {
		t.Fatalf("Check refused the populated leaf before the replacement: %v", err)
	}

	// Rename within this test's own subtree, which is the only rename cgroupfs permits, then put
	// a second real cgroup at the path the instance was pinned by.
	if err := os.Rename(original, moved); err != nil {
		t.Fatalf("rename the original cgroup within the test subtree: %v", err)
	}
	if err := os.Mkdir(original, 0o755); err != nil {
		t.Fatalf("create the replacement cgroup at the pinned path: %v", err)
	}

	impostor, err := reaper.Pin(original)
	if err != nil {
		t.Fatalf("Pin refused the replacement cgroup: %v", err)
	}
	defer impostor.Close()
	if impostor.KernelID == pinned.KernelID {
		t.Fatalf("the replacement has the pinned instance's kernel identity %d; this case proves nothing", impostor.KernelID)
	}

	err = pinned.Check()
	if !errors.Is(err, reaper.ErrInstanceChanged) {
		t.Fatalf("Check accepted a different real cgroup at the pinned path: %v", err)
	}
	if _, err := pinned.Observe(reaper.Challenge{DrainID: "guest-swap", Cutoff: 11, Generation: 7, RequestSeq: 3, InstanceID: pinned.KernelID}, 7, 3); !errors.Is(err, reaper.ErrInstanceChanged) {
		t.Fatalf("Observe read a replaced instance: %v", err)
	}

	// The refusal must not have harmed what was pinned. The original still holds its process, and
	// the replacement is empty: the pinned descriptor reaches the original, not the path's new
	// occupant.
	if err := inside.Process.Signal(unix.Signal(0)); err != nil {
		t.Fatalf("the process in the original cgroup did not survive the swap: %v", err)
	}
	if empty, err := pinned.Empty(); err != nil || empty {
		t.Fatalf("the original leaf read empty=%v, %v through the pinned descriptor; want populated", empty, err)
	}
	if empty, err := impostor.Empty(); err != nil || !empty {
		t.Fatalf("the replacement read empty=%v, %v; want empty", empty, err)
	}
	t.Logf("pinned instance %d; replacement %d at the same path; Check passed before and refused after; the original keeps its process", pinned.KernelID, impostor.KernelID)
}
