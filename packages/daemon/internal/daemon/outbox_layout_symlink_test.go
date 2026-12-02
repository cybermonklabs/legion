package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The layout above a clone, a workspace and a reviewer's own clone is made nowhere a pane user's
// symlink leads. `workspaces`, `repos` and `reviews` are 02770 of that user's group with no
// sticky bit, so a pane may rename away a name the daemon made under one of them and put a
// symlink of its own in its place; a directory made through such a link is a directory of the
// daemon's own, as the daemon's user, wherever that user chose — its home, the directory its
// legion.yaml stands in (dispatch://INFRA-3930 R4, the rule for writes). The provision may refuse,
// and nothing of the daemon's is made where the symlink leads.
func TestTheWorkspaceLayoutIsMadeNowhereAPaneUsersSymlinkLeadsTo(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	for _, tc := range []struct {
		name string
		// swapped is the name under the state directory the pane user puts its symlink at, and
		// layout makes the layout the provision would make.
		swapped string
		layout  func(t *testing.T, stateDir string, modes paneuser.Modes) error
	}{
		{
			name:    filepath.Join("workspaces", "acme"),
			swapped: filepath.Join("workspaces", "acme"),
			layout:  layoutAboveTheWorkspace,
		},
		{
			name:    filepath.Join("repos", "github.com"),
			swapped: filepath.Join("repos", "github.com"),
			layout:  layoutAboveTheWorkspace,
		},
		{
			name:    filepath.Join("reviews", "acme"),
			swapped: filepath.Join("reviews", "acme"),
			layout: func(t *testing.T, stateDir string, modes paneuser.Modes) error {
				t.Helper()
				review, err := workspace.ReviewLocation(stateDir, repo, "WIDGETS-42")
				if err != nil {
					t.Fatal(err)
				}
				return ensureReviewLayout(review, modes)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The pane user's group is this process's own: a process may give a path only to a
			// group it is in, and this pod has one user.
			modes := paneuser.ModesFor(paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"})
			root := t.TempDir()
			stateDir := filepath.Join(root, "state")
			if err := paneuser.PrepareStateDir(stateDir, modes, tmux.StateDirLayout(stateDir), quietLogger()); err != nil {
				t.Fatalf("the boot's PrepareStateDir: %v", err)
			}
			// A directory of the daemon's own, outside the state directory, as the daemon's home
			// or the directory its legion.yaml stands in is: the daemon's alone, and empty.
			daemons := filepath.Join(root, "daemons-own")
			if err := os.Mkdir(daemons, 0o700); err != nil {
				t.Fatal(err)
			}
			// What the pane user does with a name in a directory it writes: the name the daemon
			// made, gone, and a symlink of its own there in its place.
			swapped := filepath.Join(stateDir, tc.swapped)
			if err := os.RemoveAll(swapped); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(daemons, swapped); err != nil {
				t.Fatal(err)
			}

			// Whether the provision refuses or goes on is the daemon's to decide.
			_ = tc.layout(t, stateDir, modes)

			left, err := os.ReadDir(daemons)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range left {
				t.Errorf("a provision with %s a symlink to %s made %s there, which is a directory of the daemon's own: the layout is made through no symlink",
					swapped, daemons, entry.Name())
			}
		})
	}
}

// layoutAboveTheWorkspace makes the layout above the issue's clone and workspace, as a provision
// makes it before the helper runs (ensureLayout).
func layoutAboveTheWorkspace(t *testing.T, stateDir string, modes paneuser.Modes) error {
	t.Helper()
	located, err := workspace.Location(stateDir, ghrepo.MustParse("acme/widgets"), "WIDGETS-42")
	if err != nil {
		t.Fatal(err)
	}
	return ensureLayout(located, modes)
}
