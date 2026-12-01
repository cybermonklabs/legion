package paneuser

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

// modeOn is the mode the kernel holds for path, the twelve bits a chmod is written in: Go's own
// fs.FileMode spells setgid in a bit of its own rather than in 0o2000, so this is what says
// whether a mode of this package reached the disk as the table of departure D14 writes it.
func modeOn(t *testing.T, path string) uint32 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return uint32(info.Sys().(*syscall.Stat_t).Mode) & 0o7777
}

// gidOn is the group that owns path.
func gidOn(t *testing.T, path string) int {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return int(info.Sys().(*syscall.Stat_t).Gid)
}

// The modes a writer applies are the ones the disk then shows: under a pane user a file is 0640
// and a directory 02750, or 02770 where that user writes in it as well, each setgid so that a
// file made in it keeps the group. Without a pane user nothing changes: the owner-only modes
// Legion has always written, and the group -1, which is the group os.Chown leaves as it is —
// a zero there would be the root group, which no daemon but root could even give a file to.
func TestTheModesAPaneUserWritesUnderAreWhatTheDiskShows(t *testing.T) {
	t.Parallel()
	// The account stands for the operator's pane user. Its group is this process's own, since a
	// process may give a file away only to a group it is itself in.
	account := Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}

	for _, tc := range []struct {
		name              string
		modes             Modes
		file, dir, shared uint32
		group             int
	}{
		{name: "no pane user", modes: ModesFor(Account{}), file: 0o600, dir: 0o700, shared: 0o700, group: -1},
		{name: "a pane user", modes: ModesFor(account), file: 0o640, dir: 0o2750, shared: 0o2770, group: account.GID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			under := t.TempDir()
			if group := tc.modes.Group(); group != tc.group {
				t.Errorf("the group is %d, want %d", group, tc.group)
			}

			file := filepath.Join(under, "a-launch-secret")
			if err := testexec.WriteFile(file, []byte("what a pane reads"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(file, tc.modes.File()); err != nil {
				t.Fatal(err)
			}
			if on := modeOn(t, file); on != tc.file {
				t.Errorf("the file's mode is %04o, want %04o", on, tc.file)
			}
			// A chown to the modes' group leaves the file as it is without a pane user, and
			// gives it to the pane user's group with one; either way the file stays readable by
			// the group it is in now.
			if err := os.Chown(file, -1, tc.modes.Group()); err != nil {
				t.Fatalf("chown %s to the group %d: %v", file, tc.modes.Group(), err)
			}
			if gid := gidOn(t, file); gid != os.Getgid() {
				t.Errorf("the file's group is %d, want %d", gid, os.Getgid())
			}

			for name, asked := range map[string]fs.FileMode{"read": tc.modes.Dir(), "written-in": tc.modes.SharedDir()} {
				want := tc.dir
				if name == "written-in" {
					want = tc.shared
				}
				path := filepath.Join(under, "a-directory-the-pane-has-"+name)
				// The umask clears bits of the mode a directory is made with, so a writer
				// applies the mode itself; this is that second step.
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, asked); err != nil {
					t.Fatal(err)
				}
				if on := modeOn(t, path); on != want {
					t.Errorf("the mode of the directory the pane has %s is %04o, want %04o", name, on, want)
				}
			}
		})
	}
}
