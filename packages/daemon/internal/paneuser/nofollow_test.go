package paneuser

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Apply changes the mode and the group of nothing a pane user's symlink leads to, wherever in the
// path that symlink stands, and says which element it stands at. The last element is the one the
// boot and launch tests cover (TestABootRenamesAPaneUsersSymlinkAsideAndMakesItsOwnDirectory,
// tmux's TestALaunchUnderAPaneUserChangesNothingAPaneUsersSymlinkLeadsTo); an element above it is
// swapped just as easily, since a pane user writes `claude`, `panes`, `workspaces` and
// `repos/github.com` as well as what the daemon makes under them — `<state_dir>/workspaces/<owner>`
// holds the directory the daemon gives a mode to at every provision (internal/daemon's
// ensureLayout), and a symlink there would have a chown of the path below it reach the directory
// of the daemon's own that the symlink names.
func TestApplyChangesNothingASymlinkLeadsToWhereverItStands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		below, applied string
	}{
		{name: "the last element of the path", below: "swapped", applied: "swapped"},
		{name: "an element above the last", below: "swapped", applied: filepath.Join("swapped", "below")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			modes := ModesFor(Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"})
			root := t.TempDir()
			daemons := filepath.Join(root, "daemons-own")
			under := filepath.Join(daemons, "below")
			if err := os.MkdirAll(under, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{daemons, under} {
				if err := os.Chmod(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			stateDir := filepath.Join(root, "state")
			if err := os.Mkdir(stateDir, 0o700); err != nil {
				t.Fatal(err)
			}
			swapped := filepath.Join(stateDir, tc.below)
			if err := os.Symlink(daemons, swapped); err != nil {
				t.Fatal(err)
			}

			err := modes.Apply(filepath.Join(stateDir, tc.applied), modes.SharedDir())

			if err == nil {
				t.Fatalf("Apply through the symlink %s succeeded; it refuses a symlink", swapped)
			}
			if !strings.Contains(err.Error(), swapped) || !strings.Contains(err.Error(), "symlink") {
				t.Errorf("Apply refused with %q, want the refusal to name %s and say a symlink stands there", err, swapped)
			}
			for _, dir := range []string{daemons, under} {
				if mode, group := modeOn(t, dir), gidOn(t, dir); mode != 0o700 || group != os.Getgid() {
					t.Errorf("%s is %04o of group %d, from 0700 of group %d: the pane user's group now writes in a directory of the daemon's own",
						dir, mode, group, os.Getgid())
				}
			}
		})
	}
}

// Apply gives a path below a directory the daemon may pass through and not read its group and
// its mode. os.Chown and os.Chmod needed search permission (x) on every directory above the path
// and read on none, so a deployment whose state directory stands below a 0711 directory of
// another owner — a root-owned `/home`, a 0701 parent — boots today; a walk that opened each of
// those directories for reading would refuse such a boot under a pane user, which is why the walk
// opens every element above the last with O_PATH, a descriptor that asks no permission on what it
// names (rolefile.OpenAncestor). This pod has one user, which owns every directory a test makes, so the
// owner's own bits are the ones that must lack read: 0100 stands in for that 0711.
func TestApplyPassesThroughADirectoryItMayNotRead(t *testing.T) {
	t.Parallel()
	modes := ModesFor(Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"})
	passed := filepath.Join(t.TempDir(), "passed-through")
	applied := filepath.Join(passed, "state")
	if err := os.MkdirAll(applied, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(passed, 0o100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(passed, 0o700) })

	if err := modes.Apply(applied, modes.SharedDir()); err != nil {
		t.Fatalf("Apply below a directory this process may pass through and not read: %v", err)
	}

	if mode, group := modeOn(t, applied), gidOn(t, applied); mode != 0o2770 || group != os.Getgid() {
		t.Errorf("%s is %04o of group %d, want 02770 of the pane user's group %d", applied, mode, group, os.Getgid())
	}
}

// Apply gives the group and the mode of a directory to nothing that is no directory. A pane user
// that wins the race between the look at a name and the open of it — the boot's maker of a
// directory under one that user writes, a launch's maker of the claim's own Claude Code
// directory — can leave a hard link to a file the daemon owns at the name, which is that file
// under a second name, on a host whose fs.protected_hardlinks is off. A chown and a chmod through
// the open would then give that file the directory's group and 02770, which every pane writes.
func TestApplyGivesADirectorysGroupAndModeToNothingThatIsNoDirectory(t *testing.T) {
	t.Parallel()
	modes := ModesFor(Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"})
	root := t.TempDir()
	daemons := filepath.Join(root, "daemons-own")
	if err := os.Mkdir(daemons, 0o700); err != nil {
		t.Fatal(err)
	}
	held := filepath.Join(daemons, "legion.yaml")
	if err := os.WriteFile(held, []byte("postgres_dsn: postgres://db.internal.example/legion\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(root, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(stateDir, "claude")
	if err := os.Link(held, linked); err != nil {
		t.Fatal(err)
	}

	err := modes.Apply(linked, modes.SharedDir())

	if err == nil {
		t.Errorf("Apply at %s, where a hard link to %s stands, succeeded; a directory's group and mode go to no file", linked, held)
	}
	if mode := modeOn(t, held); mode != 0o600 {
		t.Errorf("%s is %04o after Apply at the hard link %s, want the 0600 the daemon wrote: the file the link names took the directory's mode", held, mode, linked)
	}
}
