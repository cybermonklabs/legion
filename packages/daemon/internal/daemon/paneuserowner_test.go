package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A boot under a pane user refuses the state directory of a daemon that provisioned before the
// pane user was set: those clones, workspaces and review clones belong to the daemon's own Unix
// user, the helper that provisions now is another user, and a provision into them would fail
// halfway through a repository. The refusal names the setting, the directory it found and the
// one `chown -R` that puts it right, and the boot re-owns nothing itself. The same state
// directory boots with no pane user, where every clone is the daemon's own as it always was.
func TestABootRefusesAWorkspaceTheDaemonOwnsUnderAPaneUser(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	for _, tc := range []struct {
		name string
		// make is what the daemon left on the volume: a clone of a repository, an issue's
		// workspace with no clone beside it, or the reviewer's own clone of an issue.
		make func(t *testing.T, located workspace.Workspace, review string)
		// names is what the refusal must name beyond the pane user and the chown.
		names func(located workspace.Workspace, review string) string
	}{
		{
			name: "a shared clone the daemon owns",
			make: func(t *testing.T, located workspace.Workspace, _ string) {
				makeDir(t, filepath.Join(located.Clone, ".git"))
			},
			names: func(located workspace.Workspace, _ string) string { return located.Clone },
		},
		{
			name: "a workspace the daemon owns",
			make: func(t *testing.T, located workspace.Workspace, _ string) {
				makeDir(t, filepath.Join(located.Dir, ".jj"))
			},
			names: func(located workspace.Workspace, _ string) string { return located.Dir },
		},
		{
			name:  "a review clone the daemon owns",
			make:  func(t *testing.T, _ workspace.Workspace, review string) { makeDir(t, filepath.Join(review, ".jj")) },
			names: func(_ workspace.Workspace, review string) string { return review },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			located, err := workspace.Location(cfg.StateDir, repo, "WIDGETS-7")
			if err != nil {
				t.Fatal(err)
			}
			review, err := workspace.ReviewLocation(cfg.StateDir, repo, "WIDGETS-7")
			if err != nil {
				t.Fatal(err)
			}
			tc.make(t, located, review)

			// The pane user of a deployment that set runtime.tmux.pane_user after this daemon had
			// provisioned: another uid than the one that owns what is on the volume, which here is
			// the test process's own.
			account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
			paneCfg, panes := standInPaneUser(cfg, account, &paneUserSwitch{})
			o := bootEnviron(paneCfg, fakeRuntime(fake.NewRuntime(), &built{}))
			o.paneUser = panes
			_, err = prepare(paneCfg, quietLogger(), o)
			if err == nil {
				t.Fatal("the boot took a state directory whose clones, workspaces and review clones belong to another user than the pane user")
			}
			for _, want := range []string{
				"runtime.tmux.pane_user is legion-pane",
				tc.names(located, review),
				"chown -R legion-pane: " + filepath.Join(workspace.CloneRoot(cfg.StateDir), "*") + " " + filepath.Join(workspace.WorkspaceRoot(cfg.StateDir), "*") + " " + filepath.Join(workspace.ReviewRoot(cfg.StateDir), "*"),
			} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal is %q, and it does not name %q", err, want)
				}
			}
			// Nothing was walked and nothing re-owned: what the daemon found it left exactly as
			// it was.
			found := tc.names(located, review)
			info, statErr := os.Stat(found)
			if statErr != nil {
				t.Fatalf("the refusal removed %s: %v", found, statErr)
			}
			if mode := info.Mode().Perm(); mode != 0o750 {
				t.Errorf("%s is %04o after the refusal, want the 0750 it was made with", found, mode)
			}

			// The same volume, with no pane user: every clone is the daemon's own, and the boot
			// says nothing of it.
			none := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
			if _, err := prepare(cfg, quietLogger(), none); err != nil {
				t.Errorf("a boot with no pane user refused the daemon's own clones: %v", err)
			}
		})
	}
}

// A boot after the remedy takes the volume as it stands. The `chown -R` the refusal names hands
// the pane user what lies below the rows of the state directory's own table — the clones under
// `repos/github.com`, the issue workspaces, the reviewers' own clones — and never a row itself:
// a row is the daemon's own directory, which it makes and gives its mode and its group at every
// boot (paneuser.PrepareStateDir), and one handed to the pane user could take neither from a
// daemon that no longer owns it and would be renamed aside by the next boot as an entry a pane
// left, stranding every clone below it. So after the remedy the ownership refusal passes, every
// row keeps its name, and the tree the helper owns below it is untouched.
//
// This pod has one user, so the pane user that owns what lies below the rows is stood in by an
// account whose uid is this process's own, which owns what this test made; the rows the boot
// makes are this process's as well, which is the daemon's own user.
func TestABootAfterTheRemedyKeepsEveryRowAndTheTreeBelowIt(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	repo := ghrepo.MustParse("acme/widgets")
	located, err := workspace.Location(cfg.StateDir, repo, "WIDGETS-7")
	if err != nil {
		t.Fatal(err)
	}
	review, err := workspace.ReviewLocation(cfg.StateDir, repo, "WIDGETS-7")
	if err != nil {
		t.Fatal(err)
	}
	below := []string{filepath.Join(located.Clone, ".git"), located.Dir, filepath.Join(review, ".jj")}
	for _, dir := range below {
		makeDir(t, dir)
	}

	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid(), GID: os.Getgid(), Home: "/var/lib/legion-pane"}
	o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	cfg, o.paneUser = standInPaneUser(cfg, account, &paneUserSwitch{})
	if _, err := prepare(cfg, quietLogger(), o); err != nil {
		t.Fatalf("the boot after the remedy, which left every row the daemon's own: %v", err)
	}

	for _, row := range []string{
		workspace.CloneRoot(cfg.StateDir),
		filepath.Join(cfg.StateDir, "workspaces"),
		workspace.ReviewRoot(cfg.StateDir),
		paneuser.CredentialsDir(cfg.StateDir),
	} {
		aside, err := filepath.Glob(row + ".pane-*")
		if err != nil {
			t.Fatal(err)
		}
		if len(aside) != 0 {
			t.Errorf("the boot renamed %s aside to %v: a row the daemon owns stays where it is", row, aside)
		}
		if _, err := os.Stat(row); err != nil {
			t.Errorf("%s is gone after the boot: %v", row, err)
		}
	}
	for _, stands := range below {
		if _, err := os.Stat(stands); err != nil {
			t.Errorf("%s is gone after the boot: %v", stands, err)
		}
	}
}

// makeDir makes dir and the directories above it, owned by this process, as a daemon that
// provisioned before the pane user was set left them.
func makeDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
}

// `legion config check` refuses the state directory the boot refuses under a pane user, in the
// boot's own words: a shared clone, an issue's workspace or a reviewer's own clone an earlier
// daemon made as its own user, whose `.git` or `.jj` belongs to that user. Both make the refusal
// in the one read they share (readTmux), before anything is written, so the check leaves the
// state directory as it found it.
func TestConfigCheckRefusesWhatAnEarlierDaemonLeftUnderAPaneUser(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	for _, tc := range []struct {
		name string
		// clone is the directory an earlier daemon left, and held the one it holds.
		clone func(located workspace.Workspace, review string) string
		held  string
	}{
		{name: "a shared clone the daemon owns", clone: func(located workspace.Workspace, _ string) string { return located.Clone }, held: ".git"},
		{name: "a workspace the daemon owns", clone: func(located workspace.Workspace, _ string) string { return located.Dir }, held: ".jj"},
		{name: "a review clone the daemon owns", clone: func(_ workspace.Workspace, review string) string { return review }, held: ".jj"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			located, err := workspace.Location(cfg.StateDir, repo, "WIDGETS-7")
			if err != nil {
				t.Fatal(err)
			}
			review, err := workspace.ReviewLocation(cfg.StateDir, repo, "WIDGETS-7")
			if err != nil {
				t.Fatal(err)
			}
			clone := tc.clone(located, review)
			makeDir(t, filepath.Join(clone, tc.held))
			account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
			cfg, panes := standInPaneUser(cfg, account, &paneUserSwitch{})

			_, _, checked := checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), *panes)

			if checked == nil {
				t.Fatalf("legion config check took a state directory whose %s belongs to the daemon's own user", clone)
			}
			for _, want := range []string{"runtime.tmux.pane_user is legion-pane", clone, "chown -R legion-pane: "} {
				if !strings.Contains(checked.Error(), want) {
					t.Errorf("the check's refusal is %q, and it does not name %q", checked, want)
				}
			}
			if _, err := os.Stat(paneuser.PaneStateDir(cfg.StateDir)); !os.IsNotExist(err) {
				t.Errorf("the check made the panes' own state directory, or could not read it: %v", err)
			}
			o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
			o.paneUser = panes
			if _, booted := prepare(cfg, quietLogger(), o); booted == nil || booted.Error() != checked.Error() {
				t.Errorf("the boot's refusal is %v, want the check's own %q", booted, checked)
			}
		})
	}
}

// A pane cannot stop a boot with what it leaves below the clones, the workspaces and the review
// clones, and `legion config check` passes the same volume. The pane user writes the layout
// these stand in, so it may put a symlink at a shared clone's name, at an issue's workspace, at a
// reviewer's own clone, or at the owner's directory above a clone, leading to a directory that
// holds a `.git` or a `.jj` of the daemon's own user; and it may move a directory of the daemon's
// that it writes to a clone's name, empty, or with another of them renamed `.git` inside it. None
// of these is a clone an earlier daemon made, so the boot goes on, and each entry stays where the
// pane left it with nothing it leads to or holds changed: the boot follows no symlink, re-owns
// nothing and renames nothing there. An entry the boot meets and passes is named in its log; one
// inside the layout the daemon makes under a pane user is not met at all, since that layout is
// what a pane may have moved. The last row is no pane's doing: a symlink at a clone's name in a
// directory an earlier daemon made, as an operator's link to a clone on another disk would be,
// which the boot follows no more than a pane's.
//
// This pod has one user, so the pane user is stood in by an account whose uid is not this
// process's, and what the test leaves as the pane would belongs to the daemon's user: a symlink
// or a directory of the daemon's own, which is the harder case for the boot to pass.
func TestABootGoesOnOverWhatAPaneLeftBelowTheClones(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	// elsewhere is a directory outside the state directory that holds held, each directory of it
	// the daemon's user's with no setgid bit, as an earlier daemon's clone is: what a boot that
	// followed a symlink to it would take for one.
	elsewhere := func(t *testing.T, held string) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "elsewhere")
		makeDir(t, filepath.Join(dir, held))
		for made := filepath.Join(dir, held); ; made = filepath.Dir(made) {
			if err := os.Chmod(made, 0o750); err != nil {
				t.Fatal(err)
			}
			if made == dir {
				return dir
			}
		}
	}
	act := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		// leave is what is left after a first boot under the pane user, given the issue's
		// workspace, the reviewer's clone and the modes the daemon makes the layout above them
		// with: the path of the entry, and the directory it leads to or is, which the boot must
		// leave as it found it.
		leave func(t *testing.T, stateDir string, located workspace.Workspace, review string, modes paneuser.Modes) (left, kept string)
		// logged is whether the boot's log names the entry.
		logged bool
	}{
		{
			name: "a symlink at a shared clone",
			leave: func(t *testing.T, _ string, located workspace.Workspace, _ string, modes paneuser.Modes) (string, string) {
				act(t, ensureLayout(located, modes))
				target := elsewhere(t, ".git")
				act(t, os.Symlink(target, located.Clone))
				return located.Clone, target
			},
		},
		{
			name: "a symlink at an issue's workspace",
			leave: func(t *testing.T, _ string, located workspace.Workspace, _ string, modes paneuser.Modes) (string, string) {
				act(t, ensureLayout(located, modes))
				target := elsewhere(t, ".jj")
				act(t, os.Symlink(target, located.Dir))
				return located.Dir, target
			},
		},
		{
			name: "a symlink at a reviewer's own clone",
			leave: func(t *testing.T, _ string, _ workspace.Workspace, review string, modes paneuser.Modes) (string, string) {
				act(t, ensureReviewLayout(review, modes))
				target := elsewhere(t, ".jj")
				act(t, os.Symlink(target, review))
				return review, target
			},
		},
		{
			name: "a symlink at the owner's directory above a shared clone",
			leave: func(t *testing.T, _ string, located workspace.Workspace, _ string, _ paneuser.Modes) (string, string) {
				owner := filepath.Dir(located.Clone)
				target := elsewhere(t, filepath.Join(filepath.Base(located.Clone), ".git"))
				act(t, os.Symlink(target, owner))
				return owner, target
			},
			logged: true,
		},
		{
			name: "a directory of the daemon's moved to a shared clone's name",
			leave: func(t *testing.T, stateDir string, located workspace.Workspace, _ string, modes paneuser.Modes) (string, string) {
				act(t, ensureLayout(located, modes))
				act(t, os.Rename(paneuser.CredentialsDir(stateDir), located.Clone))
				return located.Clone, located.Clone
			},
		},
		{
			// The pane renames the workspace layout's repository directory to `.git` inside the
			// owner's, and moves the owner's to the clone's name: a directory of the daemon's
			// holding a `.git` of the daemon's, both of the layout it makes under a pane user.
			name: "a directory of the daemon's moved to a shared clone's name with another renamed .git in it",
			leave: func(t *testing.T, _ string, located workspace.Workspace, _ string, modes paneuser.Modes) (string, string) {
				act(t, ensureLayout(located, modes))
				repository := filepath.Dir(located.Dir)
				owner := filepath.Dir(repository)
				act(t, os.Rename(repository, filepath.Join(owner, ".git")))
				act(t, os.Rename(owner, located.Clone))
				return located.Clone, filepath.Join(located.Clone, ".git")
			},
		},
		{
			name: "a symlink at a shared clone's name in a directory an earlier daemon made",
			leave: func(t *testing.T, _ string, located workspace.Workspace, _ string, _ paneuser.Modes) (string, string) {
				owner := filepath.Dir(located.Clone)
				act(t, os.Mkdir(owner, 0o750))
				act(t, os.Chmod(owner, 0o750))
				target := elsewhere(t, ".git")
				act(t, os.Symlink(target, located.Clone))
				return located.Clone, target
			},
			logged: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			located, err := workspace.Location(cfg.StateDir, repo, "WIDGETS-7")
			if err != nil {
				t.Fatal(err)
			}
			review, err := workspace.ReviewLocation(cfg.StateDir, repo, "WIDGETS-7")
			if err != nil {
				t.Fatal(err)
			}
			account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
			cfg, panes := standInPaneUser(cfg, account, &paneUserSwitch{})
			o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
			o.paneUser = panes
			// The first boot under the pane user makes the rows the pane writes in.
			if _, err := prepare(cfg, quietLogger(), o); err != nil {
				t.Fatalf("the first boot under the pane user: %v", err)
			}
			left, kept := tc.leave(t, cfg.StateDir, located, review, paneuser.ModesFor(account))
			leftBefore, keptBefore := standing(t, left), standing(t, kept)

			if _, _, err := checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), *panes); err != nil {
				t.Errorf("legion config check refused what was left at %s: %v", left, err)
			}
			var logged syncBuffer
			if _, err := prepare(cfg, slog.New(slog.NewJSONHandler(&logged, nil)), o); err != nil {
				t.Fatalf("the boot refused what was left at %s: %v", left, err)
			}

			if after := standing(t, left); after != leftBefore {
				t.Errorf("%s was %+v before the boot and is %+v after it", left, leftBefore, after)
			}
			if after := standing(t, kept); after != keptBefore {
				t.Errorf("%s, which the entry at %s leads to or is, was %+v before the boot and is %+v after it", kept, left, keptBefore, after)
			}
			if tc.logged && !strings.Contains(logged.String(), `"path":"`+left+`"`) {
				t.Errorf("the boot's log names no entry at %s:\n%s", left, logged.String())
			}
		})
	}
}

// checkGetenv is the environment `legion config check` resolves Oh My Pi from in these rows:
// LEGION_OMP_PATH naming this test binary, which is an executable, and nothing else. The boots
// beside it run no host Oh My Pi at all, since their runtime is replaced.
func checkGetenv(t *testing.T) func(string) string {
	t.Helper()
	omp, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return func(name string) string {
		if name == "LEGION_OMP_PATH" {
			return omp
		}
		return ""
	}
}

// stands is what is at a path, read with no symlink followed: its kind and mode bits, its owner
// and group, and where a symlink there leads.
type stands struct {
	mode, uid, gid uint32
	link           string
}

// standing is what stands at path, which must be there.
func standing(t *testing.T, path string) stands {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("%s is not there: %v", path, err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	found := stands{mode: uint32(stat.Mode), uid: stat.Uid, gid: stat.Gid}
	if info.Mode()&os.ModeSymlink != 0 {
		if found.link, err = os.Readlink(path); err != nil {
			t.Fatal(err)
		}
	}
	return found
}
