package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func TestABootRefusesAWorkspaceTheDaemonOwnsUnderAPaneUser(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	for _, tc := range []struct {
		name  string
		make  func(t *testing.T, located workspace.Workspace)
		names func(located workspace.Workspace) string
	}{
		{
			name: "a shared clone the daemon owns",
			make: func(t *testing.T, located workspace.Workspace) {
				makeDir(t, filepath.Join(located.Clone, ".git"))
			},
			names: func(located workspace.Workspace) string { return located.Clone },
		},
		{
			name: "a workspace the daemon owns",
			make: func(t *testing.T, located workspace.Workspace) {
				makeDir(t, filepath.Join(located.Dir, ".jj"))
			},
			names: func(located workspace.Workspace) string { return located.Dir },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			located, err := workspace.Location(cfg.StateDir, repo, "WIDGETS-7")
			if err != nil {
				t.Fatal(err)
			}
			tc.make(t, located)

			account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
			paneCfg, panes := standInPaneUser(cfg, account, &paneUserSwitch{})
			o := bootEnviron(paneCfg, fakeRuntime(fake.NewRuntime(), &built{}))
			o.paneUser = panes
			_, err = prepare(paneCfg, quietLogger(), o)
			if err == nil {
				t.Fatal("the boot took a state directory whose clones and workspaces belong to another user than the pane user")
			}
			for _, want := range []string{
				"runtime.tmux.pane_user is legion-pane",
				tc.names(located),
				"chown -R legion-pane: " + filepath.Join(workspace.CloneRoot(cfg.StateDir), "*") + " " + filepath.Join(workspace.WorkspaceRoot(cfg.StateDir), "*") + "`",
			} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal is %q, and it does not name %q", err, want)
				}
			}
			found := tc.names(located)
			info, statErr := os.Stat(found)
			if statErr != nil {
				t.Fatalf("the refusal removed %s: %v", found, statErr)
			}
			if mode := info.Mode().Perm(); mode != 0o750 {
				t.Errorf("%s is %04o after the refusal, want the 0750 it was made with", found, mode)
			}

			none := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
			if _, err := prepare(cfg, quietLogger(), none); err != nil {
				t.Errorf("a boot with no pane user refused the daemon's own clones: %v", err)
			}
		})
	}

	t.Run("a retired review clone the daemon owns", func(t *testing.T) {
		t.Parallel()
		cfg := testConfig(t)
		review, err := workspace.ReviewLocation(cfg.StateDir, repo, "WIDGETS-7")
		if err != nil {
			t.Fatal(err)
		}
		makeDir(t, filepath.Join(review, ".jj"))
		account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
		paneCfg, panes := standInPaneUser(cfg, account, &paneUserSwitch{})
		o := bootEnviron(paneCfg, fakeRuntime(fake.NewRuntime(), &built{}))
		o.paneUser = panes
		if _, err := prepare(paneCfg, quietLogger(), o); err != nil {
			t.Errorf("the boot under a pane user refused a retired review clone of the daemon's own, which the daemon removes itself: %v", err)
		}
	})
}

func TestABootAfterTheRemedyKeepsEveryRowAndTheTreeBelowIt(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	repo := ghrepo.MustParse("acme/widgets")
	located, err := workspace.Location(cfg.StateDir, repo, "WIDGETS-7")
	if err != nil {
		t.Fatal(err)
	}
	below := []string{filepath.Join(located.Clone, ".git"), located.Dir}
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

func makeDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
}

func TestConfigCheckRefusesWhatAnEarlierDaemonLeftUnderAPaneUser(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	for _, tc := range []struct {
		name  string
		clone func(located workspace.Workspace) string
		held  string
	}{
		{name: "a shared clone the daemon owns", clone: func(located workspace.Workspace) string { return located.Clone }, held: ".git"},
		{name: "a workspace the daemon owns", clone: func(located workspace.Workspace) string { return located.Dir }, held: ".jj"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			located, err := workspace.Location(cfg.StateDir, repo, "WIDGETS-7")
			if err != nil {
				t.Fatal(err)
			}
			clone := tc.clone(located)
			makeDir(t, filepath.Join(clone, tc.held))
			account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
			cfg, panes := standInPaneUser(cfg, account, &paneUserSwitch{})

			_, _, checked := checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), *panes, "")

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

func TestABootGoesOnOverWhatAPaneLeftBelowTheClones(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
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
		name   string
		leave  func(t *testing.T, stateDir string, located workspace.Workspace, modes paneuser.Modes) (left, kept string)
		logged bool
	}{
		{
			name: "a symlink at a shared clone",
			leave: func(t *testing.T, _ string, located workspace.Workspace, modes paneuser.Modes) (string, string) {
				act(t, ensureLayout(located, modes))
				target := elsewhere(t, ".git")
				act(t, os.Symlink(target, located.Clone))
				return located.Clone, target
			},
		},
		{
			name: "a symlink at an issue's workspace",
			leave: func(t *testing.T, _ string, located workspace.Workspace, modes paneuser.Modes) (string, string) {
				act(t, ensureLayout(located, modes))
				target := elsewhere(t, ".jj")
				act(t, os.Symlink(target, located.Dir))
				return located.Dir, target
			},
		},
		{
			name: "a symlink at the owner's directory above a shared clone",
			leave: func(t *testing.T, _ string, located workspace.Workspace, _ paneuser.Modes) (string, string) {
				owner := filepath.Dir(located.Clone)
				target := elsewhere(t, filepath.Join(filepath.Base(located.Clone), ".git"))
				act(t, os.Symlink(target, owner))
				return owner, target
			},
			logged: true,
		},
		{
			name: "a directory of the daemon's moved to a shared clone's name",
			leave: func(t *testing.T, stateDir string, located workspace.Workspace, modes paneuser.Modes) (string, string) {
				act(t, ensureLayout(located, modes))
				act(t, os.Rename(paneuser.CredentialsDir(stateDir), located.Clone))
				return located.Clone, located.Clone
			},
		},
		{
			name: "a directory of the daemon's moved to a shared clone's name with another renamed .git in it",
			leave: func(t *testing.T, _ string, located workspace.Workspace, modes paneuser.Modes) (string, string) {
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
			leave: func(t *testing.T, _ string, located workspace.Workspace, _ paneuser.Modes) (string, string) {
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
			account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
			cfg, panes := standInPaneUser(cfg, account, &paneUserSwitch{})
			o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
			o.paneUser = panes
			if _, err := prepare(cfg, quietLogger(), o); err != nil {
				t.Fatalf("the first boot under the pane user: %v", err)
			}
			left, kept := tc.leave(t, cfg.StateDir, located, paneuser.ModesFor(account))
			leftBefore, keptBefore := standing(t, left), standing(t, kept)

			if _, _, err := checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), *panes, ""); err != nil {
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

type stands struct {
	mode, uid, gid uint32
	link           string
}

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
