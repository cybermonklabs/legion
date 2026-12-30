//go:build linux

package launcher

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func init() {
	coverRoleInitTemporaries = ownTemporaries
	runWithSandboxScratch = runWithLinuxScratch
	mainHelpers[launcherScratchMount] = mountLauncherScratch
}

const launcherScratchMount = "LAUNCHER_TEST_SCRATCH_MOUNT"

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
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Cloneflags:  unix.CLONE_NEWUSER | unix.CLONE_NEWNS,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: uid, HostID: uid, Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: gid, HostID: gid, Size: 1}},
			AmbientCaps: []uintptr{unix.CAP_SYS_ADMIN},
		}
		return cmd.Run()
	}
	return fmt.Errorf("no launcher scratch mount point outside the sandbox paths (/srv, /media, /mnt)")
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
