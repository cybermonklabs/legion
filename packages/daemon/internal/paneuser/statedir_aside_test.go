package paneuser

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var paneWritableRows = []string{filepath.Join("panes", "credentials"), filepath.Join("repos", "github.com")}

func testLayout(stateDir string) []LayoutDir {
	return []LayoutDir{
		{Path: PaneStateDir(stateDir), PaneWrites: true},
		{Path: CredentialsDir(stateDir), PaneWrites: true},
		{Path: filepath.Join(stateDir, "repos"), PaneWrites: true},
		{Path: filepath.Join(stateDir, "repos", "github.com"), PaneWrites: true},
	}
}

func quietBoot() *slog.Logger { return slog.New(slog.DiscardHandler) }

var asideName = regexp.MustCompile(`\.pane-[0-9]{8}T[0-9]{6}Z$`)

// A pane cannot stop a boot with a symlink of its own. The pane user writes `<state_dir>/panes`
// and `<state_dir>/repos`, so it may remove `panes/credentials` or `repos/github.com`, which the
// daemon made, and put a symlink of its own in their place. The boot does not refuse to start
// over one: it renames the symlink aside in the same directory, with no symlink followed, makes
// its own directory with the mode and the group Modes gives it, and logs one line naming both
// paths. The symlink itself is what moves, so what it named — a directory of the daemon's own,
// its home or the directory its legion.yaml stands in — keeps its mode and its group, and an
// operator finds the pane's own symlink under the aside name.
func TestABootRenamesAPaneUsersSymlinkAsideAndMakesItsOwnDirectory(t *testing.T) {
	t.Parallel()
	for _, below := range paneWritableRows {
		t.Run(below, func(t *testing.T) {
			modes := ModesFor(Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"})
			root := t.TempDir()
			stateDir := filepath.Join(root, "state")
			if err := PrepareStateDir(stateDir, modes, testLayout(stateDir), quietBoot()); err != nil {
				t.Fatalf("the first boot's PrepareStateDir: %v", err)
			}
			daemons := filepath.Join(root, "daemons-own")
			if err := os.Mkdir(daemons, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(daemons, 0o700); err != nil {
				t.Fatal(err)
			}
			swapped := filepath.Join(stateDir, below)
			if err := os.Remove(swapped); err != nil {
				t.Fatalf("remove %s as the pane user may: %v", swapped, err)
			}
			if err := os.Symlink(daemons, swapped); err != nil {
				t.Fatal(err)
			}
			logs := &bytes.Buffer{}

			err := PrepareStateDir(stateDir, modes, testLayout(stateDir), bootLogger(logs))

			if err != nil {
				t.Fatalf("the boot over the pane user's symlink at %s refused: %v; a pane cannot stop a boot", swapped, err)
			}
			aside := asideBeside(t, swapped)
			if target, err := os.Readlink(aside); err != nil || target != daemons {
				t.Errorf("%s reads %q (%v), want the pane user's own symlink to %s, moved exactly as it stood", aside, target, err, daemons)
			}
			if mode, group := modeOn(t, daemons), gidOn(t, daemons); mode != 0o700 || group != os.Getgid() {
				t.Errorf("a boot with %s a symlink to %s made that directory %04o of group %d, from 0700 of group %d: the pane user's group now writes in a directory of the daemon's own",
					swapped, daemons, mode, group, os.Getgid())
			}
			standsAsTheDaemons(t, swapped, modes)
			oneLineNames(t, logs.String(), swapped, aside, "stood=symlink")
		})
	}
}

// A pane cannot stop a boot with a directory of its own either. A pane makes its own directories
// under `<state_dir>/panes` and `<state_dir>/repos` — its provisioning credential's, its clones —
// and one of them standing where the daemon makes a directory of the layout belongs to the pane
// user and not to the daemon, which may neither write it nor give it away. The boot renames it
// aside with everything in it, makes its own directory at the name, and logs one line naming
// both paths.
//
// This pod has one user, so the second owner is stood in by moving the uid the daemon takes for
// its own (daemonUID) rather than by making a directory of another user's, as the pane user
// itself is stood in by an account whose uid is not this process's: with the uid moved, the
// directory this test makes is a directory of an owner that is not the daemon, which is what a
// pane's own directory is to the boot.
//
//nolint:paralleltest // it sets daemonUID, a variable of the whole test binary.
func TestABootRenamesAPaneUsersOwnDirectoryAsideAndMakesItsOwn(t *testing.T) {
	for _, below := range paneWritableRows {
		t.Run(below, func(t *testing.T) {
			modes := ModesFor(Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"})
			stateDir := filepath.Join(t.TempDir(), "state")
			if err := PrepareStateDir(stateDir, modes, testLayout(stateDir), quietBoot()); err != nil {
				t.Fatalf("the first boot's PrepareStateDir: %v", err)
			}
			swapped := filepath.Join(stateDir, below)
			if err := os.Remove(swapped); err != nil {
				t.Fatalf("remove %s as the pane user may: %v", swapped, err)
			}
			if err := os.Mkdir(swapped, 0o700); err != nil {
				t.Fatal(err)
			}
			const wrote = "what the pane wrote"
			if err := os.WriteFile(filepath.Join(swapped, "its-own-file"), []byte(wrote), 0o600); err != nil {
				t.Fatal(err)
			}
			own := daemonUID
			daemonUID = os.Getuid() + 1
			t.Cleanup(func() { daemonUID = own })
			logs := &bytes.Buffer{}

			err := PrepareStateDir(stateDir, modes, testLayout(stateDir), bootLogger(logs))

			if err != nil {
				t.Fatalf("the boot over the pane user's own directory at %s refused: %v; a pane cannot stop a boot", swapped, err)
			}
			aside := asideBeside(t, swapped)
			body, err := os.ReadFile(filepath.Join(aside, "its-own-file"))
			if err != nil || string(body) != wrote {
				t.Errorf("%s holds %q (%v), want the pane user's own directory, moved with the file in it", aside, body, err)
			}
			standsAsTheDaemons(t, swapped, modes)
			oneLineNames(t, logs.String(), swapped, aside, "directory of uid")
		})
	}
}

func bootLogger(logs *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

func asideBeside(t *testing.T, path string) string {
	t.Helper()
	asides := asidesBeside(t, path)
	switch len(asides) {
	case 0:
		entries, err := os.ReadDir(filepath.Dir(path))
		if err != nil {
			t.Fatalf("read %s: %v", filepath.Dir(path), err)
		}
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}
		t.Fatalf("nothing beside %s is named %s.pane-<UTC time>; %s holds %s", path, filepath.Base(path), filepath.Dir(path), strings.Join(names, ", "))
	case 1:
	default:
		t.Fatalf("%s holds both %s and %s: a boot renames one entry aside under one name", filepath.Dir(path), filepath.Base(asides[0]), filepath.Base(asides[1]))
	}
	if found := filepath.Base(asides[0]); !asideName.MatchString(found) {
		t.Errorf("the boot renamed the pane's entry to %s, want the shape %s.pane-<UTC time>, as 20261201T150300Z", found, filepath.Base(path))
	}
	return asides[0]
}

func standsAsTheDaemons(t *testing.T, path string, modes Modes) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if !info.IsDir() {
		t.Fatalf("%s is a %s, want the directory the daemon makes for itself", path, info.Mode().Type())
	}
	if mode, group := modeOn(t, path), gidOn(t, path); mode != rawMode(modes.SharedDir()) || group != modes.Group() {
		t.Errorf("%s is %04o of group %d, want %04o of group %d: the mode and the group of a directory the pane user writes in",
			path, mode, group, rawMode(modes.SharedDir()), modes.Group())
	}
}

func oneLineNames(t *testing.T, logs, path, aside, stood string) {
	t.Helper()
	named := []string{}
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if strings.Contains(line, aside) {
			named = append(named, line)
		}
	}
	if len(named) != 1 {
		t.Fatalf("%d lines of the boot's log name %s, want the one line that says what it renamed aside; the log reads:\n%s", len(named), aside, logs)
	}
	for _, holds := range []string{"path=" + path, "aside=" + aside, stood} {
		if !strings.Contains(named[0], holds) {
			t.Errorf("the boot logged %q, want it to name %q", named[0], holds)
		}
	}
}
