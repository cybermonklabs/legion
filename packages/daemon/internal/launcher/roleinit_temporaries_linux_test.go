//go:build linux

package launcher

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

func init() {
	coverRoleInitTemporaries = ownTemporaries
	runWithSandboxScratch = runWithLinuxScratch
	mainHelpers[launcherScratchMount] = mountLauncherScratch
}

const launcherScratchMount = "LAUNCHER_TEST_SCRATCH_MOUNT"

const launcherIPCProbeEnv = "LAUNCHER_TEST_IPC_PROBE"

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
	launcherSegmentGone = "gone (EINVAL)"
)

func reportLauncherIPC(t *testing.T, own, segment string) {
	t.Helper()
	fmt.Println(launcherIPCLine + own)
	id, err := strconv.Atoi(segment)
	if err != nil {
		t.Fatal(err)
	}
	var desc unix.SysvShmDesc
	_, err = unix.SysvShmCtl(id, unix.IPC_STAT, &desc)
	switch {
	case errors.Is(err, unix.EINVAL):
		fmt.Println(launcherSegmentLine + launcherSegmentGone)
	case err != nil:
		fmt.Printf("%sIPC_STAT failed: %v\n", launcherSegmentLine, err)
	default:
		fmt.Printf("%svisible, %d bytes\n", launcherSegmentLine, desc.Segsz)
	}
}

// TestATestDatabaseRunsInAnIPCNamespaceThatNoOtherTestProcessShares checks the scratch re-exec
// that gives each test database its own System V shared memory.
func TestATestDatabaseRunsInAnIPCNamespaceThatNoOtherTestProcessShares(t *testing.T) {
	t.Parallel()
	if os.Getenv(launcherScratchRoot) == "" {
		t.Fatalf("UNKNOWN: launcher scratch re-exec did not set %s", launcherScratchRoot)
	}
	own, err := os.Readlink("/proc/self/ns/ipc")
	if err != nil {
		t.Fatalf("read this test's IPC namespace: %v", err)
	}
	if segment := os.Getenv(launcherIPCProbeEnv); segment != "" {
		reportLauncherIPC(t, own, segment)
		return
	}
	if err := helperCopyRefusal(); err != nil {
		t.Fatal(err)
	}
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
	cmd := exec.CommandContext(testwait.Context(t), exe, append(reentry(t, t.Name()), "-test.v")...)
	cmd.Env = mergeEnv(os.Environ(), []string{
		launcherIPCProbeEnv + "=" + strconv.Itoa(id), launcherScratchOptIn + "=1", launcherScratchRoot + "=",
	})
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the child that reports its IPC namespace ended so: %v\n%s", err, out)
	}
	said := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		for _, key := range []string{launcherIPCLine, launcherSegmentLine} {
			if rest, found := strings.CutPrefix(line, key); found {
				if _, found := said[key]; found {
					t.Fatalf("the scratch child reported %q twice:\n%s", key, out)
				}
				said[key] = rest
			}
		}
	}
	childIPC := said[launcherIPCLine]
	number, prefixed := strings.CutPrefix(childIPC, "ipc:[")
	number, suffixed := strings.CutSuffix(number, "]")
	if _, err := strconv.ParseUint(number, 10, 64); !prefixed || !suffixed || err != nil {
		t.Fatalf("missing or invalid child IPC namespace report:\n%s", out)
	}
	if childIPC == own {
		t.Errorf("the scratch child shares this test's IPC namespace %s:\n%s", own, out)
	}
	if segment, ok := said[launcherSegmentLine]; !ok {
		t.Fatalf("missing child segment report:\n%s", out)
	} else if segment != launcherSegmentGone {
		t.Fatalf("the scratch child reported segment %d as %q, want EINVAL:\n%s", id, segment, out)
	}
	t.Logf("scratch re-exec moved from IPC namespace %s to %s and IPC_STAT returned EINVAL for parent segment %d", own, childIPC, id)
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
	if err := os.Unsetenv(launcherScratchOptIn); err != nil {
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
