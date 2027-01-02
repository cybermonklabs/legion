//go:build linux

package reaper

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func fakeCgroup(t *testing.T, populated string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated "+populated+"\nfrozen 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.kill"), nil, 0o200); err != nil {
		t.Fatal(err)
	}
	return dir
}

// pinFake is an Instance over an ordinary directory, for the reads that go through the pinned
// descriptor and never ask what the path names: Empty and the files under it. Check refuses such
// a directory, because it is not a cgroup v2 filesystem, so a test of Check must use pinLeaf.
func pinFake(t *testing.T, path string) *Instance {
	t.Helper()
	dir, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	kernel, err := kernelHandle(int(dir.Fd()))
	if err != nil {
		t.Skipf("this filesystem answers no kernel handle for %s: %v", path, err)
	}
	return &Instance{path: path, dir: dir, handle: kernel, KernelID: kernelID(kernel)}
}

// cgroupRoot is where a delegated cgroup v2 subtree is mounted when the machine running these
// tests has one.
const cgroupRoot = "/sys/fs/cgroup"

// RequireCgroup2Env names the variable that turns the skip below into a failure. A leg that is
// supposed to exercise the cgroup rules sets it, so that leg cannot report green by skipping
// them: a skip and a pass are the same string to a reader, and the skip is the dangerous one.
const RequireCgroup2Env = "LEGION_REQUIRE_CGROUP2"

// leafCgroup makes a real cgroup v2 leaf, or skips. There is no fake for this: Pin and Check
// require a cgroup v2 filesystem and the kernel's own handle, which only the kernel can give.
func leafCgroup(t *testing.T) string {
	t.Helper()
	absent := func(format string, args ...any) {
		t.Helper()
		if os.Getenv(RequireCgroup2Env) != "" {
			t.Fatalf(format, args...)
		}
		t.Skipf(format, args...)
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(cgroupRoot, &fs); err != nil || fs.Type != unix.CGROUP2_SUPER_MAGIC {
		absent("no cgroup v2 at %s: type=%#x error=%v", cgroupRoot, fs.Type, err)
		return ""
	}
	leaf, err := os.MkdirTemp(cgroupRoot, "legion-reaper-")
	if err != nil {
		absent("no writable cgroup v2 delegation at %s: %v", cgroupRoot, err)
		return ""
	}
	t.Cleanup(func() {
		_ = os.WriteFile(filepath.Join(leaf, "cgroup.kill"), []byte("1"), 0)
		_ = os.Remove(leaf)
	})
	return leaf
}

// pinLeaf pins a real cgroup v2 leaf with production Pin, or skips.
func pinLeaf(t *testing.T) *Instance {
	t.Helper()
	pinned, err := Pin(leafCgroup(t))
	if err != nil {
		t.Fatalf("Pin refused a real cgroup leaf: %v", err)
	}
	t.Cleanup(func() { _ = pinned.Close() })
	return pinned
}

// populatedLeaf pins a real cgroup v2 leaf holding one live process, and returns the call that
// empties it. The process is cloned straight into the pinned instance, never migrated.
func populatedLeaf(t *testing.T) (*Instance, func()) {
	t.Helper()
	pinned := pinLeaf(t)
	inside := exec.Command("/bin/sleep", "300")
	inside.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: pinned.FD()}
	if err := inside.Start(); err != nil {
		t.Fatalf("clone into the pinned leaf: %v", err)
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		_ = inside.Process.Kill()
		_, _ = inside.Process.Wait()
	}
	t.Cleanup(stop)
	return pinned, stop
}
