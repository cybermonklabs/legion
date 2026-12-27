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

// swapRealCgroupLeaf proves the pinned instance survives a real replacement at its own path. The
// kernel refuses to rename a cgroup directory (EPERM), so the replacement is done with mounts:
// a private path is bind-mounted to one real cgroup leaf and pinned by that path, then a second,
// distinct real leaf is mounted over the same path. The path then names a different real cgroup
// while both leaves stay intact.
//
// Every mount is made in this guest's own disposable mount namespace, with the mount point marked
// private first, so nothing propagates anywhere. There is no fallback: a kernel that refuses any
// of this fails the test rather than reporting a weaker check as a pass.
func swapRealCgroupLeaf(t *testing.T) {
	t.Helper()
	const root = "/sys/fs/cgroup"
	var fs unix.Statfs_t
	if err := unix.Statfs(root, &fs); err != nil || fs.Type != unix.CGROUP2_SUPER_MAGIC {
		t.Fatalf("need cgroup v2 at %s: type=%#x error=%v", root, fs.Type, err)
	}

	original, second := makeLeaf(t, root, "legion-swap-original-"), makeLeaf(t, root, "legion-swap-second-")

	// The private path the instance is pinned by. It is this test's own directory, never a path
	// anything else names.
	mountRoot := t.TempDir()
	pinnedPath := filepath.Join(mountRoot, "pinned")
	if err := os.Mkdir(pinnedPath, 0o755); err != nil {
		t.Fatalf("create the private mount point: %v", err)
	}
	// Mark the mount point private before mounting anything on it, so no mount here can
	// propagate to a peer and reach the host.
	if err := unix.Mount(mountRoot, mountRoot, "", unix.MS_BIND, ""); err != nil {
		t.Fatalf("bind the private mount root: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(mountRoot, unix.MNT_DETACH) })
	if err := unix.Mount("", mountRoot, "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		t.Fatalf("make the private mount root private: %v", err)
	}

	if err := unix.Mount(original, pinnedPath, "", unix.MS_BIND, ""); err != nil {
		t.Fatalf("bind the original leaf to the private path: %v", err)
	}
	unmountOriginal := func() { _ = unix.Unmount(pinnedPath, unix.MNT_DETACH) }
	t.Cleanup(unmountOriginal)

	pinned, err := reaper.Pin(pinnedPath)
	if err != nil {
		t.Fatalf("Pin refused the bind-mounted cgroup leaf: %v", err)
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

	// Mount the second leaf over the same path. The path now names a different real cgroup, and
	// both leaves are intact: the original is still mounted underneath and still holds its
	// process.
	if err := unix.Mount(second, pinnedPath, "", unix.MS_BIND, ""); err != nil {
		t.Fatalf("mount the second leaf over the pinned path: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(pinnedPath, unix.MNT_DETACH) })

	impostor, err := reaper.Pin(pinnedPath)
	if err != nil {
		t.Fatalf("Pin refused the second leaf at the pinned path: %v", err)
	}
	defer impostor.Close()
	if impostor.KernelID == pinned.KernelID {
		t.Fatalf("both leaves answer kernel identity %d; this case proves nothing", impostor.KernelID)
	}

	if err := pinned.Check(); !errors.Is(err, reaper.ErrInstanceChanged) {
		t.Fatalf("Check accepted a different real cgroup at the pinned path: %v", err)
	}
	if _, err := pinned.Observe(reaper.Challenge{DrainID: "guest-swap", Cutoff: 11, Generation: 7, RequestSeq: 3, InstanceID: pinned.KernelID}, 7, 3); !errors.Is(err, reaper.ErrInstanceChanged) {
		t.Fatalf("Observe read a replaced instance: %v", err)
	}

	// The refusal did not harm what was pinned. The original still holds its process, read
	// through the pinned descriptor rather than the path, and the second leaf is empty.
	if err := inside.Process.Signal(unix.Signal(0)); err != nil {
		t.Fatalf("the process in the original cgroup did not survive the swap: %v", err)
	}
	if empty, err := pinned.Empty(); err != nil || empty {
		t.Fatalf("the original leaf read empty=%v, %v through the pinned descriptor; want populated", empty, err)
	}
	if empty, err := impostor.Empty(); err != nil || !empty {
		t.Fatalf("the second leaf read empty=%v, %v; want empty", empty, err)
	}

	// Both real leaves are still there, under their own paths, untouched by any of this.
	for _, leaf := range []string{original, second} {
		if _, err := reaper.Pin(leaf); err != nil {
			t.Fatalf("a real leaf did not survive the swap: %s: %v", leaf, err)
		}
	}
	t.Logf("pinned instance %d; second leaf %d mounted over the same path; Check passed before and refused after; both leaves intact and the original keeps its process", pinned.KernelID, impostor.KernelID)
}

// makeLeaf creates a real cgroup v2 leaf and kills and removes it afterwards.
func makeLeaf(t *testing.T, root, prefix string) string {
	t.Helper()
	leaf, err := os.MkdirTemp(root, prefix)
	if err != nil {
		t.Fatalf("create child cgroup: %v", err)
	}
	t.Cleanup(func() {
		_ = os.WriteFile(filepath.Join(leaf, "cgroup.kill"), []byte("1"), 0)
		_ = os.Remove(leaf)
	})
	return leaf
}
