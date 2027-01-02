package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/tmux"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func TestTheWorkspaceLayoutIsMadeNowhereAPaneUsersSymlinkLeadsTo(t *testing.T) {
	t.Parallel()
	for _, name := range []string{filepath.Join("workspaces", "acme"), filepath.Join("repos", "github.com")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			modes := paneuser.ModesFor(paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"})
			root := t.TempDir()
			stateDir := filepath.Join(root, "state")
			if err := paneuser.PrepareStateDir(stateDir, modes, tmux.StateDirLayout(stateDir), quietLogger()); err != nil {
				t.Fatalf("the boot's PrepareStateDir: %v", err)
			}
			daemons := filepath.Join(root, "daemons-own")
			if err := os.Mkdir(daemons, 0o700); err != nil {
				t.Fatal(err)
			}
			swapped := filepath.Join(stateDir, name)
			if err := os.RemoveAll(swapped); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(daemons, swapped); err != nil {
				t.Fatal(err)
			}

			_ = layoutAboveTheWorkspace(t, stateDir, modes)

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

func layoutAboveTheWorkspace(t *testing.T, stateDir string, modes paneuser.Modes) error {
	t.Helper()
	located, err := workspace.Location(stateDir, ghrepo.MustParse("acme/widgets"), "WIDGETS-42")
	if err != nil {
		t.Fatal(err)
	}
	return ensureLayout(located, modes)
}
