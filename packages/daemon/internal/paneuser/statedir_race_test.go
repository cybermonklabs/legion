package paneuser

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// paneEntryKinds are what a pane can leave at a name the boot makes a directory of its own at:
// each makes one under path, and stood is the word the boot's line names it by.
var paneEntryKinds = []struct {
	name  string
	stood string
	put   func(t *testing.T, path string)
}{
	{name: "a symlink", stood: "stood=symlink", put: func(t *testing.T, path string) {
		t.Helper()
		if err := os.Symlink(t.TempDir(), path); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "a file", stood: "stood=file", put: func(t *testing.T, path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("what the pane wrote"), 0o600); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "a directory of the pane user's", stood: "directory of uid", put: func(t *testing.T, path string) {
		t.Helper()
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}},
}

// paneOwnsWhatThisTestMakes has every directory the rest of t makes stand to the boot as the
// pane user's own rather than the daemon's. This pod has one user, so the second owner is stood
// in by moving the uid the daemon takes for its own (daemonUID), as
// TestABootRenamesAPaneUsersOwnDirectoryAsideAndMakesItsOwn does; t may not be parallel.
func paneOwnsWhatThisTestMakes(t *testing.T) {
	t.Helper()
	own := daemonUID
	daemonUID = os.Getuid() + 1
	t.Cleanup(func() { daemonUID = own })
}

// raceAt has the boot meet a pane's loop at path, as beforeMake lets a test: the first times calls
// of the boot's own make of that directory find, between the rename aside of what stood there and
// the mkdir, an entry put back at the name. It answers how many it put back.
func raceAt(t *testing.T, path string, times int, put func(t *testing.T, path string)) *int {
	t.Helper()
	count := 0
	beforeMake = func(made string) {
		if made != path || count == times {
			return
		}
		count++
		put(t, made)
	}
	t.Cleanup(func() { beforeMake = nil })
	return &count
}

// asidesBeside is every name beside path a boot renamed a pane's entry to,
// `<name>.pane-<UTC time>` and what follows it where two were renamed within one second.
func asidesBeside(t *testing.T, path string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Dir(path), err)
	}
	var asides []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), filepath.Base(path)+".pane-") {
			asides = append(asides, filepath.Join(filepath.Dir(path), entry.Name()))
		}
	}
	return asides
}

// linesNaming is every line of logs that holds each of words.
func linesNaming(logs string, words ...string) []string {
	var named []string
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		holds := true
		for _, word := range words {
			holds = holds && strings.Contains(line, word)
		}
		if holds {
			named = append(named, line)
		}
	}
	return named
}

// A pane cannot stop a boot by winning the race between the boot's rename aside of its entry and
// the boot's make of the daemon's own directory at that name. The pane user writes
// `<state_dir>/panes` and `<state_dir>/repos`, so a loop of that user's can put an entry back at
// `panes/credentials` or `repos/github.com` the moment the boot has renamed the last one aside,
// and the boot's mkdir then meets it. A loop in a pane outlives a daemon's restart, so it can try
// at every boot. The boot tries its make again from the look at the name: the entry put back is
// renamed aside in turn, with one log line of its own, and the daemon's own directory stands at
// the name with its mode and its group. The race is run at one fixed point of the boot
// (beforeMake) rather than by a loop of the test's own, so each row meets it every time.
//
// Not parallel: a row moves the hook the boot calls (beforeMake), and a directory row the uid the
// boot takes for its own (paneOwnsWhatThisTestMakes).
//
//nolint:paralleltest // it sets beforeMake, a hook of the whole test binary; it sets daemonUID, a variable of the whole test binary.
func TestABootGoesOnWhenAPanePutsAnEntryBackBeforeItMakesItsStateDir(t *testing.T) {
	for _, below := range paneWritableRows {
		for _, kind := range paneEntryKinds {
			t.Run(below+"/"+kind.name, func(t *testing.T) {
				modes := ModesFor(Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"})
				stateDir := filepath.Join(t.TempDir(), "state")
				if err := PrepareStateDir(stateDir, modes, testLayout(stateDir), quietBoot()); err != nil {
					t.Fatalf("the first boot's PrepareStateDir: %v", err)
				}
				// What the pane user does between two boots: the name the daemon made, gone, and
				// an entry of its own there; and, at the boot, the same once more the moment the
				// boot has renamed that one aside.
				swapped := filepath.Join(stateDir, below)
				if err := os.Remove(swapped); err != nil {
					t.Fatalf("remove %s as the pane user may: %v", swapped, err)
				}
				kind.put(t, swapped)
				if kind.name == "a directory of the pane user's" {
					paneOwnsWhatThisTestMakes(t)
				}
				put := raceAt(t, swapped, 1, kind.put)
				logs := &bytes.Buffer{}

				err := PrepareStateDir(stateDir, modes, testLayout(stateDir), bootLogger(logs))

				if err != nil {
					t.Fatalf("the boot refused, with a pane's entry put back at %s after its rename aside: %v; a pane cannot stop a boot", swapped, err)
				}
				if *put != 1 {
					t.Fatalf("the boot's make of %s met the pane's loop %d times, want once: the row proves nothing", swapped, *put)
				}
				standsAsTheDaemons(t, swapped, modes)
				asides := asidesBeside(t, swapped)
				if len(asides) != 2 {
					t.Fatalf("beside %s stand %q, want the two entries the pane left, each renamed aside", swapped, asides)
				}
				for _, aside := range asides {
					if named := linesNaming(logs.String(), "aside="+aside+" "); len(named) != 1 || !strings.Contains(named[0], "path="+swapped+" ") || !strings.Contains(named[0], kind.stood) {
						t.Errorf("the boot's lines naming %s are %q, want one naming %s and %q; the log reads:\n%s", aside, named, swapped, kind.stood, logs)
					}
				}
			})
		}
	}
}

// A pane whose loop wins the race at every one of the boot's attempts to make its directory does
// not stop the boot either. The boot tries makeDirAttempts times, renaming aside the entry it
// finds at each, and then logs one line naming the directory it could not make and goes on
// without it: every other directory of the layout is made, and what needs the one missing — a
// provision's credential, a clone — fails when it runs, naming it. The entry the pane put back
// last is what stands at the name.
//
// Not parallel: it moves the hook the boot calls (beforeMake).
//
//nolint:paralleltest // it sets beforeMake, a hook of the whole test binary.
func TestABootGoesOnWithoutAStateDirAPaneTakesAtEveryAttempt(t *testing.T) {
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
			symlink := paneEntryKinds[0].put
			put := raceAt(t, swapped, makeDirAttempts, symlink)
			logs := &bytes.Buffer{}

			err := PrepareStateDir(stateDir, modes, testLayout(stateDir), bootLogger(logs))

			if err != nil {
				t.Fatalf("the boot refused, with a pane's loop winning every attempt at %s: %v; a pane cannot stop a boot", swapped, err)
			}
			if *put != makeDirAttempts {
				t.Fatalf("the boot's make of %s met the pane's loop %d times, want each of its %d attempts", swapped, *put, makeDirAttempts)
			}
			if info, err := os.Lstat(swapped); err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Errorf("%s is %v (%v) after the boot, want the pane's last symlink, which the boot did not take", swapped, info, err)
			}
			if asides := asidesBeside(t, swapped); len(asides) != makeDirAttempts-1 {
				t.Errorf("beside %s stand %d entries renamed aside, want %d: each attempt's look but the first renames aside what the pane put back", swapped, len(asides), makeDirAttempts-1)
			}
			gaveUp := linesNaming(logs.String(), "path="+swapped+" ", "attempts")
			if len(gaveUp) != 1 {
				t.Errorf("the boot logged %d lines that it went on without %s, want one; the log reads:\n%s", len(gaveUp), swapped, logs)
			}
			for _, row := range testLayout(stateDir) {
				if row.Path == swapped {
					continue
				}
				if info, err := os.Lstat(row.Path); err != nil || !info.IsDir() {
					t.Errorf("%s is %v (%v) after the boot, want the daemon's directory: one directory a pane took stops the making of no other", row.Path, info, err)
				}
			}
		})
	}
}

// Each entry a pane can leave where the boot makes a directory of its own inside a directory the
// pane user writes is renamed aside with one line, and the boot goes on: a symlink
// (TestABootRenamesAPaneUsersSymlinkAsideAndMakesItsOwnDirectory), a directory of the pane
// user's (TestABootRenamesAPaneUsersOwnDirectoryAsideAndMakesItsOwn), a file, and a directory of
// the pane user's that holds an empty `.git`. What a pane leaves below such a directory — an
// empty `.git`, a directory named for no repository with a `.git` in it — is not the boot's to
// read here: it stands where the pane left it, the boot names none of it, and it goes on.
//
// Not parallel: a directory row moves the uid the boot takes for its own
// (paneOwnsWhatThisTestMakes).
//
//nolint:paralleltest // it sets daemonUID, a variable of the whole test binary.
func TestABootPassesEachEntryAPaneLeftWhereItMakesItsStateDir(t *testing.T) {
	for _, below := range paneWritableRows {
		for _, tc := range []struct {
			name string
			// leave is what the pane did to swapped, the daemon's directory, between two boots,
			// answering the entry it left; renamed is whether that entry stood at swapped itself,
			// which the boot renames aside, or below it, which the boot leaves as it stands.
			leave   func(t *testing.T, swapped string) string
			renamed bool
			stood   string
		}{
			{name: "a file", renamed: true, stood: "stood=file", leave: func(t *testing.T, swapped string) string {
				t.Helper()
				removeAsThePaneMay(t, swapped)
				paneEntryKinds[1].put(t, swapped)
				return swapped
			}},
			{name: "a directory of the pane user's that holds an empty .git", renamed: true, stood: "directory of uid", leave: func(t *testing.T, swapped string) string {
				t.Helper()
				removeAsThePaneMay(t, swapped)
				if err := os.MkdirAll(filepath.Join(swapped, ".git"), 0o700); err != nil {
					t.Fatal(err)
				}
				paneOwnsWhatThisTestMakes(t)
				return swapped
			}},
			{name: "an empty .git below the daemon's directory", leave: func(t *testing.T, swapped string) string {
				t.Helper()
				left := filepath.Join(swapped, ".git")
				if err := os.Mkdir(left, 0o700); err != nil {
					t.Fatal(err)
				}
				return left
			}},
			{name: "a name that is no repository's below the daemon's directory", leave: func(t *testing.T, swapped string) string {
				t.Helper()
				left := filepath.Join(swapped, "x.git")
				if err := os.MkdirAll(filepath.Join(left, ".git"), 0o700); err != nil {
					t.Fatal(err)
				}
				return left
			}},
		} {
			t.Run(below+"/"+tc.name, func(t *testing.T) {
				modes := ModesFor(Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"})
				stateDir := filepath.Join(t.TempDir(), "state")
				if err := PrepareStateDir(stateDir, modes, testLayout(stateDir), quietBoot()); err != nil {
					t.Fatalf("the first boot's PrepareStateDir: %v", err)
				}
				swapped := filepath.Join(stateDir, below)
				left := tc.leave(t, swapped)
				logs := &bytes.Buffer{}

				err := PrepareStateDir(stateDir, modes, testLayout(stateDir), bootLogger(logs))

				if err != nil {
					t.Fatalf("the boot over what a pane left at %s refused: %v; a pane cannot stop a boot", left, err)
				}
				standsAsTheDaemons(t, swapped, modes)
				if !tc.renamed {
					if _, err := os.Lstat(left); err != nil {
						t.Errorf("%s is gone after the boot (%v), want it where the pane left it", left, err)
					}
					if logs.Len() != 0 {
						t.Errorf("the boot logged, over %s below its own directory:\n%s\nwant nothing: it reads no name below that directory", left, logs)
					}
					return
				}
				aside := asideBeside(t, swapped)
				oneLineNames(t, logs.String(), swapped, aside, tc.stood)
			})
		}
	}
}

// removeAsThePaneMay removes the daemon's directory at path, as the pane user may remove a name in
// a directory it writes.
func removeAsThePaneMay(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove %s as the pane user may: %v", path, err)
	}
}
