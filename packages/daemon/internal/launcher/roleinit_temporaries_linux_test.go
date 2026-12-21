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
	"testing"
)

func init() {
	coverRoleInitTemporaries = ownTemporaries
	prepareNamespaceScratch = enterNamespaceScratch
}

// enterNamespaceScratch re-enters the main Bazel test in a private mount namespace. The
// sandbox's writable /tmp and /dev/shm are both hidden by role-init, and its TEST_TMPDIR is
// too long for Unix sockets. Use a short private mount that does not cover the Bazel files,
// and drop the mount capability before starting any test.
func enterNamespaceScratch() error {
	const setupEnv = "LEGION_TEST_LAUNCHER_SANDBOX"
	mode := os.Getenv(setupEnv)
	if (mode != "1" && mode != "mount") || os.Getenv(namespaceScratchEnv) != "" {
		return nil
	}
	if mode == "1" && os.Getenv("GITHUB_ACTIONS") != "true" {
		probe := exec.Command("unshare", "--map-current-user", "--mount", "/bin/true")
		if err := probe.Run(); err != nil {
			// Keep the non-namespace tests runnable. The namespace rows check their own
			// prerequisites and skip as usual on unsupported hosts.
			return os.Setenv(namespaceScratchEnv, "/dev/shm")
		}
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	tool := "unshare"
	args := []string{"--map-current-user", "--mount", "--keep-caps"}
	if mode == "mount" {
		// Use the syscall: mount(8) requires uid 0, even with a mount capability in this namespace.
		scratch, err := launcherScratchMount(self)
		if err != nil {
			return err
		}
		if err := mountTmpfs(scratch, "mode=0700"); err != nil {
			return fmt.Errorf("mount launcher scratch at %s: %w", scratch, err)
		}
		if err := os.Setenv(namespaceScratchEnv, scratch); err != nil {
			return err
		}
		tool = "setpriv"
		args = []string{"--ambient-caps=-all", "--inh-caps=-all", "--"}
	} else if err := os.Setenv(setupEnv, "mount"); err != nil {
		return err
	}
	executable, err := exec.LookPath(tool)
	if err != nil {
		return err
	}
	argv := append(append([]string{executable}, args...), self)
	return syscall.Exec(executable, append(argv, os.Args[1:]...), os.Environ())
}

// launcherScratchMount finds a short directory outside the checkout, the test's output
// base, and its temporary directories, which may be on different filesystems.
func launcherScratchMount(self string) (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	// The pin is a source runfile, so its symlink reaches the checkout outside the output base.
	pin := filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), ".bazelversion")
	needed := []string{self, cwd, os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_TMPDIR"), os.Getenv("GOTMPDIR"), os.TempDir(), pin}
	for i, path := range needed {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			needed[i] = resolved
		}
	}
	for _, base := range []string{"/mnt", "/media", "/srv"} {
		if slices.ContainsFunc(needed, func(path string) bool {
			return path == base || strings.HasPrefix(path, base+"/")
		}) {
			continue
		}
		if info, err := os.Lstat(base); err == nil && info.IsDir() {
			return base, nil
		}
	}
	return "", fmt.Errorf("no short mount point outside the launcher test's files: %q", needed)
}

func TestLauncherScratchMountKeepsSourceRunfilesVisible(t *testing.T) {
	// Not parallel: it supplies a runfiles directory in the process environment.
	runfiles := t.TempDir()
	const workspace = "launcher-fixture"
	t.Setenv("TEST_SRCDIR", runfiles)
	t.Setenv("TEST_WORKSPACE", workspace)
	self := filepath.Join(runfiles, "launcher_test")
	before, err := launcherScratchMount(self)
	if err != nil {
		t.Fatal(err)
	}
	pin := filepath.Join(runfiles, workspace, ".bazelversion")
	if err := os.MkdirAll(filepath.Dir(pin), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(before, pin); err != nil {
		t.Fatal(err)
	}
	if after, _ := launcherScratchMount(self); after == before {
		t.Fatalf("mount %s would hide the checkout reached by %s", after, pin)
	}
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
