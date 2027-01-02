package cgroupprobe

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
)

const (
	ownLayoutEnv    = "LEGION_PROBE_OWN_LAYOUT"
	ownTargetEnv    = "LEGION_PROBE_OWN_TARGET"
	ownDecoyEnv     = "LEGION_PROBE_OWN_DECOY"
	ownParentMntEnv = "LEGION_PROBE_OWN_PARENT_MNT"
)

// ownCgroupRoutesAgree proves, on a real kernel, the identity an executor with no delegated
// subtree records for the cgroup it is in. Every reading is compared with the handle of this
// guest's own cgroup directory at /sys/fs/cgroup, pinned directly.
//
// It then reads the identity again in a mount namespace of its own for each layout CI puts an
// executor in: the tree moved elsewhere, as a remote build action sees it at /dev/cgroup; the
// tree covered, as Bazel's linux-sandbox covers it with a fresh sysfs; and the tree covered by a
// different real cgroup, which only the membership check can refuse. In each, the path the
// executor read before is checked to be blind, so a pass cannot come from it.
//
// The routes that read a directory are proven before anything that needs PIDFD_GET_INFO, so a
// kernel whose pidfd route fails still shows what the directory routes read.
func ownCgroupRoutesAgree(t *testing.T) {
	t.Helper()
	const root = "/sys/fs/cgroup"
	var fs unix.Statfs_t
	if err := unix.Statfs(root, &fs); err != nil || fs.Type != unix.CGROUP2_SUPER_MAGIC {
		t.Fatalf("need cgroup v2 at %s: type=%#x error=%v", root, fs.Type, err)
	}
	self := membership(t, os.Getpid())
	ownDir := filepath.Join(root, self)
	direct, err := reaper.Pin(ownDir)
	if err != nil {
		t.Fatalf("pin this guest's own cgroup %s: %v", ownDir, err)
	}
	want := direct.KernelID
	_ = direct.Close()

	if own, err := reaper.ReadOwnCgroup(); err != nil || own.ID != want || own.Via == reaper.ViaPidfd {
		t.Fatalf("ReadOwnCgroup = %+v, %v; want cgroup %d read from a directory such as %s", own, err, want, ownDir)
	}
	moved := t.TempDir()
	requireLayout(t, "moved", ownDir, want, filepath.Join(moved, self), 0, ownTargetEnv+"="+moved)

	if id, err := reaper.PidfdCgroupID(os.Getpid()); err != nil || id != want {
		t.Fatalf("PIDFD_GET_INFO gave cgroup %d, %v; the directory's handle is %d", id, err, want)
	}
	// The control: a process in another cgroup must read as that cgroup through the pidfd, or
	// the agreement above could come from a route that answers one number for everything.
	other, err := reaper.Pin(makeLeaf(t, root, "legion-own-other-"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	inside := exec.Command("/bin/sleep", "300")
	inside.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: other.FD()}
	insidePID, err := orphans.Start(inside)
	if err != nil {
		t.Fatalf("clone into the other cgroup: %v", err)
	}
	t.Cleanup(func() { _ = inside.Process.Kill(); _ = inside.Wait(); orphans.Done(insidePID) })
	if id, err := reaper.PidfdCgroupID(insidePID); err != nil || id != other.KernelID || id == want {
		t.Fatalf("PIDFD_GET_INFO gave cgroup %d, %v for a process in cgroup %d; this guest is in %d", id, err, other.KernelID, want)
	}
	requireLayout(t, "covered", ownDir, want, reaper.ViaPidfd, 0)

	// The decoy: a real cgroup at the same relative path under another leaf, so that mounting
	// the leaf over /sys/fs/cgroup puts a real cgroup other than this guest's at its path.
	decoy := makeLeaf(t, root, "legion-own-decoy-")
	decoyOwn := filepath.Join(decoy, self)
	if err := os.MkdirAll(decoyOwn, 0o755); err != nil {
		t.Fatalf("create the decoy cgroup: %v", err)
	}
	t.Cleanup(func() {
		for dir := decoyOwn; dir != decoy; dir = filepath.Dir(dir) {
			_ = os.Remove(dir)
		}
	})
	decoyPin, err := reaper.Pin(decoyOwn)
	if err != nil {
		t.Fatal(err)
	}
	decoyID := decoyPin.KernelID
	_ = decoyPin.Close()
	if decoyID == want {
		t.Fatalf("the decoy answers this guest's own cgroup %d; this case proves nothing", want)
	}
	requireLayout(t, "decoy", ownDir, want, reaper.ViaPidfd, decoyID, ownDecoyEnv+"="+decoy)
	t.Logf("cgroup %d read the same from %s, with the tree moved, through the pidfd, covered, and covered by cgroup %d; a process in cgroup %d read as %d", want, ownDir, decoyID, other.KernelID, other.KernelID)
}

// requireLayout reads the own cgroup in one layout and requires the reading and the route, and
// requires that ownDir, the path read before, is blind there: it pins nothing, or the decoy.
func requireLayout(t *testing.T, layout, ownDir string, want uint64, wantVia string, wantAtPath uint64, env ...string) {
	t.Helper()
	id, via, atPath := readOwnInLayout(t, layout, env...)
	if atPath != wantAtPath {
		t.Fatalf("in the %s layout %s is cgroup %d, want %d; this layout proves nothing", layout, ownDir, atPath, wantAtPath)
	}
	if id != want || via != wantVia {
		t.Fatalf("in the %s layout ReadOwnCgroup read cgroup %d via %s; want %d via %s", layout, id, via, want, wantVia)
	}
}

// readOwnInLayout runs TestOwnCgroupLayout in a mount namespace of its own and returns what it
// read: ReadOwnCgroup's answer, and the cgroup at this guest's own path under /sys/fs/cgroup, or
// 0 where nothing pins there.
func readOwnInLayout(t *testing.T, layout string, env ...string) (uint64, string, uint64) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestOwnCgroupLayout$", "-test.count=1", "-test.v")
	cmd.Env = append(append(os.Environ(), ownLayoutEnv+"="+layout, ownParentMntEnv+"="+strconv.FormatUint(mountNamespace(t), 10)), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS, Pdeathsig: syscall.SIGKILL}
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	// This guest reaps its descendants' orphans, so the child is held from that reaper until
	// this Wait has read its status: a status reaped elsewhere would read as a failure here.
	pid, err := orphans.Start(cmd)
	if err == nil {
		err = cmd.Wait()
		orphans.Done(pid)
	}
	out := output.Bytes()
	t.Logf("the %s layout printed:\n%s", layout, out)
	if err != nil {
		t.Fatalf("the %s layout failed: %v", layout, err)
	}
	var id, atPath uint64
	var via string
	read, pinned := false, false
	for _, line := range strings.Split(string(out), "\n") {
		if _, err := fmt.Sscanf(line, "own-cgroup %d %q", &id, &via); err == nil {
			read = true
		}
		if _, err := fmt.Sscanf(line, "path-cgroup %d", &atPath); err == nil {
			pinned = true
		}
	}
	if !read || !pinned {
		t.Fatalf("the %s layout printed no reading", layout)
	}
	return id, via, atPath
}

// mountNamespace is the inode of this process's mount namespace.
func mountNamespace(t *testing.T) uint64 {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Stat("/proc/self/ns/mnt", &st); err != nil {
		t.Fatalf("read this process's mount namespace: %v", err)
	}
	return st.Ino
}

// TestOwnCgroupLayout is the re-executed half of ownCgroupRoutesAgree. In a mount namespace of
// its own, made private before anything is mounted, it arranges the cgroup mounts into one
// layout and prints what ReadOwnCgroup reads there.
func TestOwnCgroupLayout(t *testing.T) {
	t.Parallel()
	layout := os.Getenv(ownLayoutEnv)
	if layout == "" {
		t.Skip("re-executed by the own case of TestCgroupProbe only")
	}
	// Every mount below changes the namespace it runs in. It must be a namespace of its own,
	// not the guest's, or a layout would cover the guest's cgroup tree for every later case.
	parent, err := strconv.ParseUint(os.Getenv(ownParentMntEnv), 10, 64)
	if err != nil {
		t.Fatalf("the parent gave no mount namespace: %v", err)
	}
	if mine := mountNamespace(t); mine == parent {
		t.Fatalf("this process is still in its parent's mount namespace %d; it mounts nothing there", mine)
	}
	const root = "/sys/fs/cgroup"
	self := membership(t, os.Getpid())
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		t.Fatalf("make this mount namespace recursively private: %v", err)
	}
	requirePrivate(t, root)
	switch layout {
	case "moved":
		target := os.Getenv(ownTargetEnv)
		if err := unix.Mount(root, target, "", unix.MS_BIND, ""); err != nil {
			t.Fatalf("bind %s at %s: %v", root, target, err)
		}
		if err := unix.Mount("", target, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
			t.Fatalf("make the bind at %s read-only: %v", target, err)
		}
		if err := unix.Unmount(root, unix.MNT_DETACH); err != nil {
			t.Fatalf("unmount %s: %v", root, err)
		}
	case "covered":
		if err := unix.Mount("tmpfs", root, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "size=1m"); err != nil {
			t.Fatalf("cover %s: %v", root, err)
		}
	case "decoy":
		if err := unix.Mount(os.Getenv(ownDecoyEnv), root, "", unix.MS_BIND, ""); err != nil {
			t.Fatalf("cover %s with the decoy cgroup: %v", root, err)
		}
	default:
		t.Fatalf("no layout %q", layout)
	}
	var atPath uint64
	if pinned, err := reaper.Pin(filepath.Join(root, self)); err == nil {
		atPath = pinned.KernelID
		_ = pinned.Close()
	} else {
		t.Logf("nothing pins at this process's path under %s: %v", root, err)
	}
	fmt.Printf("path-cgroup %d\n", atPath)
	own, err := reaper.ReadOwnCgroup()
	if err != nil {
		t.Fatalf("ReadOwnCgroup in the %s layout: %v", layout, err)
	}
	fmt.Printf("own-cgroup %d %q\n", own.ID, own.Via)
}
