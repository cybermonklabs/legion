package paneuser

import (
	"os"
	"path/filepath"
	"testing"
)

// A boot under a pane user changes the mode and the group of no path that a pane user's symlink
// leads to. `<state_dir>/panes` and `<state_dir>/repos` are 02770 of the pane user's group with no
// sticky bit, so the pane user may rename or remove `panes/credentials` and `repos/github.com`,
// which the daemon made, and put a symlink of its own in their place. PrepareStateDir runs at
// every boot, and os.Chown and os.Chmod follow a symlink: a pane user that points one of those
// two names at a directory of the daemon's own (its home, the directory of its legion.yaml) has
// the next boot give that directory to the pane user's group, writable (02770), which lets every
// pane write where only the daemon may (dispatch://INFRA-3930 R4: a pane cannot act as the
// daemon). The tester found this on INFRA-3930; the daemon may refuse the boot, or replace the
// symlink with a directory of its own, but the directory the symlink names keeps its mode and its
// group.
func TestPrepareStateDirChangesNothingAPaneUsersSymlinkLeadsTo(t *testing.T) {
	for _, below := range []string{
		filepath.Join("panes", "credentials"),
		filepath.Join("repos", "github.com"),
	} {
		t.Run(below, func(t *testing.T) {
			// The pane user's group is this process's own: a process may give a path only to a
			// group it is in, and this pod has one user.
			modes := ModesFor(Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"})
			root := t.TempDir()
			stateDir := filepath.Join(root, "state")
			if err := PrepareStateDir(stateDir, modes, testLayout(stateDir), quietBoot()); err != nil {
				t.Fatalf("the first boot's PrepareStateDir: %v", err)
			}
			// A directory of the daemon's own, outside the state directory, as the daemon's home
			// or the directory its legion.yaml stands in is: the daemon's alone.
			daemons := filepath.Join(root, "daemons-own")
			if err := os.Mkdir(daemons, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(daemons, 0o700); err != nil {
				t.Fatal(err)
			}
			beforeMode, beforeGroup := modeOn(t, daemons), gidOn(t, daemons)
			// What the pane user does between two boots: the name the daemon made, gone, and a
			// symlink of its own there in its place.
			swapped := filepath.Join(stateDir, below)
			if err := os.Remove(swapped); err != nil {
				t.Fatalf("remove %s as the pane user may: %v", swapped, err)
			}
			if err := os.Symlink(daemons, swapped); err != nil {
				t.Fatal(err)
			}

			// The next boot. Whether it refuses or goes on is the daemon's to decide.
			_ = PrepareStateDir(stateDir, modes, testLayout(stateDir), quietBoot())

			if mode, group := modeOn(t, daemons), gidOn(t, daemons); mode != beforeMode || group != beforeGroup {
				t.Errorf("a boot with %s a symlink to %s made that directory %04o of group %d, from %04o of group %d: the pane user's group now writes in a directory of the daemon's own",
					swapped, daemons, mode, group, beforeMode, beforeGroup)
			}
		})
	}
}
