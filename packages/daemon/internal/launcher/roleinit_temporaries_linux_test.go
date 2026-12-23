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

// The sandbox gives the action a writable TEST_TMPDIR, but its absolute path can already
// fill sun_path. Bind just the fixture directory at a short path outside the mounts role-init
// replaces. The extra user namespace grants the mount without changing the tests' UID or GID.
func runWithLinuxScratch() error {
	tmp := os.Getenv("TEST_TMPDIR")
	if !filepath.IsAbs(tmp) {
		return fmt.Errorf("launcher scratch needs an absolute TEST_TMPDIR, got %q", tmp)
	}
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
		scratch, err := os.MkdirTemp(tmp, "launcher-scratch-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(scratch)
		uid, gid := os.Getuid(), os.Getgid()
		cmd := exec.Command(exe, os.Args[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.Env = append(os.Environ(), launcherScratchRoot+"="+scratch, launcherScratchMount+"="+mount)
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
	if err := unix.Mount(os.Getenv(launcherScratchRoot), mount, "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("bind scratch at %s: %w", mount, err)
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
	// Both Go and child tools make their scratch here. The short spelling also keeps
	// socket fixtures from falling back to the runner's /tmp.
	for _, name := range []string{launcherScratchRoot, "TMPDIR", "GOTMPDIR"} {
		if err := os.Setenv(name, mount); err != nil {
			return err
		}
	}
	return unix.Exec(stageSelf, os.Args, os.Environ())
}

// ownTemporaries is what a role-init the package's role layout starts (useRoleLayout) does before
// role-init's own body: it holds its mounts to itself and covers every directory role-init carries
// mounts under (RoleCover.replaced's carried: /tmp, /var/tmp, the lock directories, /dev/shm) with
// a memory filesystem of its own, as the stage of TestARoleRunsInNamespacesOfItsOwn covers its own
// /tmp and /dev/shm (runStage).
//
// The launcher under test runs in the test process, so role-init's mount namespace starts as a copy
// of the machine's, and role-init carries every mount it finds under those directories into the
// role (carryOver). A machine's /tmp may carry a mount of another process's at any moment, one this
// user cannot even stat (a `runsc do` network namespace's was one), and a role-init that met one
// failed the role's start, and with it a case about something else. An issue pod's container holds
// only the mounts its pod spec names; this is the test's container, which should hold none.
//
// The memory filesystem hides what the machine's directory held, but the mounts under it stay
// listed in this namespace's table, locked where the kernel copied them. Each gets a memory
// filesystem of the case's own at its path, parents first, as runStage's own does, so a role-init
// that carries every listed mount from its path (carryOver, mountsUnder) carries empty ones and
// nothing of the machine's. The mounts are read from mountinfo itself, so the stand-ins do not
// depend on which mounts mountsUnder answers.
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

// mountPointsUnder is every mount point this namespace's mountinfo lists strictly under dir, read
// whole (ownMountLines), sorted so each comes after every point above it, and each once.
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
