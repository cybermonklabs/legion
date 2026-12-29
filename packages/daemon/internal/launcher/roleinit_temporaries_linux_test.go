//go:build linux

package launcher

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func init() {
	coverRoleInitTemporaries = ownTemporaries
	runWithSandboxScratch = runWithLinuxScratch
	mainHelpers[launcherScratchMount] = mountLauncherScratch
	mainHelpers[launcherIPCProbeEnv] = reportLauncherIPC
}

const launcherScratchMount = "LAUNCHER_TEST_SCRATCH_MOUNT"

const launcherIPCProbeEnv = "LAUNCHER_TEST_IPC_PROBE"

// launcherScratchAttr clones the process that runs the package's tests. It takes an IPC namespace
// of its own because PostgreSQL keys a cluster's shared memory segment by the device and inode
// numbers of its data directory, and writes both into the segment's header: under gVisor a freed
// device minor is handed out again at once and each new memory filesystem starts its inode numbers
// near 1, so two test processes' data directories can carry the same pair. A segment one process
// left behind then matches another's cluster, and its server stops with "pre-existing shared memory
// block ... is still in use" while the first process is attached to it.
func launcherScratchAttr(uid, gid int) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		Cloneflags:  unix.CLONE_NEWUSER | unix.CLONE_NEWNS | unix.CLONE_NEWIPC,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: uid, HostID: uid, Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: gid, HostID: gid, Size: 1}},
		AmbientCaps: []uintptr{unix.CAP_SYS_ADMIN},
	}
}

func runWithLinuxScratch() error {
	tmp := os.Getenv("TEST_TMPDIR")
	if !filepath.IsAbs(tmp) {
		return fmt.Errorf("launcher scratch needs an absolute TEST_TMPDIR, got %q", tmp)
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(tmp, &fs); err != nil {
		return fmt.Errorf("read the filesystem of TEST_TMPDIR %s: %w", tmp, err)
	}
	fmt.Fprintf(os.Stderr, "launcher scratch: TEST_TMPDIR %s is on a filesystem of type %#x\n", tmp, fs.Type)
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	for _, mount := range []string{"/srv", "/media", "/mnt"} {
		if slices.ContainsFunc([]string{tmp, exe, cwd}, func(path string) bool {
			return path == mount || strings.HasPrefix(path, mount+"/")
		}) {
			continue
		}
		if info, err := os.Stat(mount); err != nil || !info.IsDir() {
			continue
		}
		uid, gid := os.Getuid(), os.Getgid()
		cmd := exec.Command(exe, os.Args[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.Env = append(os.Environ(), launcherScratchMount+"="+mount)
		cmd.SysProcAttr = launcherScratchAttr(uid, gid)
		return cmd.Run()
	}
	return fmt.Errorf("no launcher scratch mount point outside the sandbox paths (/srv, /media, /mnt)")
}

const (
	launcherIPCLine     = "ipc "
	launcherSegmentLine = "segment "
	launcherSegmentSeen = "visible"
)

// reportLauncherIPC runs in a child cloned with launcherScratchAttr. It says which IPC namespace it
// is in, and whether the shared memory segment whose identifier it was given is one it can read.
func reportLauncherIPC() {
	own, err := os.Readlink("/proc/self/ns/ipc")
	if err != nil {
		own = "unreadable: " + err.Error()
	}
	fmt.Println(launcherIPCLine + own)
	id, err := strconv.Atoi(os.Getenv(launcherIPCProbeEnv))
	if err != nil {
		fmt.Println(launcherSegmentLine + "no identifier: " + err.Error())
		return
	}
	var desc unix.SysvShmDesc
	if _, err := unix.SysvShmCtl(id, unix.IPC_STAT, &desc); err != nil {
		fmt.Printf("%sgone: %v\n", launcherSegmentLine, err)
		return
	}
	fmt.Printf("%s%s, %d bytes\n", launcherSegmentLine, launcherSegmentSeen, desc.Segsz)
}

// A test database's server refuses to start on a shared memory segment another process still holds,
// and under gVisor two test processes' data directories can carry the same device and inode numbers,
// which is the whole key PostgreSQL uses. The flag that keeps one process's segments out of another's
// reach is in launcherScratchAttr, so this case starts a child with those attributes and asks it.
func TestATestDatabaseRunsInAnIPCNamespaceThatNoOtherTestProcessShares(t *testing.T) {
	t.Parallel()
	id, err := unix.SysvShmGet(unix.IPC_PRIVATE, os.Getpagesize(), unix.IPC_CREAT|0o600)
	if err != nil {
		t.Fatalf("make a shared memory segment: %v", err)
	}
	t.Cleanup(func() {
		if _, err := unix.SysvShmCtl(id, unix.IPC_RMID, nil); err != nil {
			t.Errorf("remove the shared memory segment %d: %v", id, err)
		}
	})
	var desc unix.SysvShmDesc
	if _, err := unix.SysvShmCtl(id, unix.IPC_STAT, &desc); err != nil {
		t.Fatalf("this process cannot read the segment %d it made: %v; the case cannot tell a namespace of its own from a segment that is not there", id, err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), launcherIPCProbeEnv+"="+strconv.Itoa(id))
	cmd.SysProcAttr = launcherScratchAttr(os.Getuid(), os.Getgid())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the child that reports its IPC namespace ended so: %v\n%s", err, out)
	}
	said := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		for _, key := range []string{launcherIPCLine, launcherSegmentLine} {
			if rest, found := strings.CutPrefix(line, key); found {
				said[key] = rest
			}
		}
	}
	if strings.HasPrefix(said[launcherSegmentLine], launcherSegmentSeen) {
		t.Errorf("a child of the test process read the segment %d this process made (%s); want a child that cannot, since a test database's server stops on another process's leftover segment\n%s",
			id, said[launcherSegmentLine], out)
	}
	own, err := os.Readlink("/proc/self/ns/ipc")
	switch {
	case err != nil:
		t.Logf("this process cannot read its own IPC namespace (%v), so the segment alone says what the child shares", err)
	case said[launcherIPCLine] == own:
		t.Errorf("the child is in the test process's own IPC namespace %s, want one of its own", own)
	default:
		t.Logf("the test process is in the IPC namespace %s and its child in %s, which cannot read the segment %d (%s)",
			own, said[launcherIPCLine], id, said[launcherSegmentLine])
	}
}

func mountLauncherScratch() {
	if err := execWithLauncherScratch(); err != nil {
		fmt.Fprintln(os.Stderr, "TestMain: prepare launcher scratch:", err)
		os.Exit(1)
	}
}

func execWithLauncherScratch() error {
	if err := privateMounts(); err != nil {
		return err
	}
	mount := os.Getenv(launcherScratchMount)
	if err := mountTmpfs(mount, "mode=0700"); err != nil {
		return fmt.Errorf("mount a memory filesystem at %s: %w", mount, err)
	}
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil {
		return err
	}
	if err := os.Unsetenv(launcherScratchMount); err != nil {
		return err
	}
	if err := os.Unsetenv("LEGION_TEST_LAUNCHER_SHORT_SCRATCH"); err != nil {
		return err
	}
	for _, name := range []string{launcherScratchRoot, "TMPDIR", "GOTMPDIR"} {
		if err := os.Setenv(name, mount); err != nil {
			return err
		}
	}
	return unix.Exec(stageSelf, os.Args, os.Environ())
}

func ownTemporaries(cover RoleCover) error {
	if err := privateMounts(); err != nil {
		return fmt.Errorf("hold the test role-init's mounts to itself: %w", err)
	}
	return eachReplaced(cover, func(replaced roleReplacement, path string) error {
		if !replaced.carried {
			return nil
		}
		if err := mountTmpfs(path, "size=16m"); err != nil {
			return fmt.Errorf("cover %s: %w", path, err)
		}
		hidden, err := mountPointsUnder(path)
		if err != nil {
			return err
		}
		for _, point := range hidden {
			if err := os.MkdirAll(point, 0o755); err != nil {
				return fmt.Errorf("stand in for %s: %w", point, err)
			}
			if err := mountTmpfs(point, "size=1m"); err != nil {
				return fmt.Errorf("stand in for %s: %w", point, err)
			}
		}
		return nil
	})
}

func mountPointsUnder(dir string) ([]string, error) {
	mounts, err := ownMountLines()
	if err != nil {
		return nil, fmt.Errorf("read this namespace's mounts: %w", err)
	}
	var points []string
	for _, mount := range mounts {
		if strings.HasPrefix(mount.point, dir+"/") {
			points = append(points, mount.point)
		}
	}
	slices.Sort(points)
	return slices.Compact(points), nil
}
