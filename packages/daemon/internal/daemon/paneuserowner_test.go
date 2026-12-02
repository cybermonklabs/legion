package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A boot under a pane user refuses the state directory of a daemon that provisioned before the
// pane user was set: those clones, workspaces and review clones belong to the daemon's own Unix
// user, the helper that provisions now is another user, and a provision into them would fail
// halfway through a repository (R4, D15). The refusal names the setting, the directory it found
// and the one `chown -R` that puts it right, and the boot re-owns nothing itself. The same state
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
			name:  "a workspace the daemon owns",
			make:  func(t *testing.T, located workspace.Workspace, _ string) { makeDir(t, located.Dir) },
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
			o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
			o.paneUser = paneUserOf(t, account, &paneUserSwitch{})
			_, err = prepare(cfg, quietLogger(), o)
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
	o.paneUser = paneUserOf(t, account, &paneUserSwitch{})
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
