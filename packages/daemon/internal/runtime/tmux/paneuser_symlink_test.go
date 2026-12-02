package tmux

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

// A launch under a pane user changes the mode and the group of no path that a pane user's symlink
// leads to. A deployment that configures no repository works each issue in
// `<state_dir>/workspaces/<issue>`, which the launch makes and gives to the pane user's group
// every time it runs (workspaceDir). `<state_dir>/workspaces` is 02770 of that group with no
// sticky bit, so a pane may rename its own working directory away and put a symlink of its own in
// its place; os.Chown and os.Chmod follow it, and the next launch of the issue gives the directory
// it names, writable (02770), to the pane user's group. A pane that points it at the daemon's home
// writes in the daemon's home (dispatch://INFRA-3930 R4: a pane cannot act as the daemon). The
// same holds of `<state_dir>/claude/<claim>`, which every Claude Code launch gives to the group
// under the pane-writable `<state_dir>/claude`. The tester found this on INFRA-3930; the launch
// may refuse, but the directory the symlink names keeps its mode.
func TestALaunchUnderAPaneUserChangesNothingAPaneUsersSymlinkLeadsTo(t *testing.T) {
	account := thisAccount(t)
	stateDir := t.TempDir()
	if err := paneuser.PrepareStateDir(stateDir, paneuser.ModesFor(account), StateDirLayout(stateDir), quietLog()); err != nil {
		t.Fatalf("prepare the state directory under a pane user: %v", err)
	}
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.StateDir = stateDir
		o.PaneUser = paneUserOf(t, account, &recordingSwitch{}, "")
	})
	spec := f.spec(t, claim.RoleTester)
	// A deployment that configures no repository: the issue is worked under
	// `<state_dir>/workspaces/<issue>`, which the launch makes itself.
	spec.Repository, spec.DefaultBranch = ghrepo.Repository{}, ""
	working, err := WorkspaceDir(stateDir, spec.Repository, spec.Issue)
	if err != nil {
		t.Fatal(err)
	}
	// A directory of the daemon's own, outside the state directory: its home, or the directory
	// its legion.yaml stands in.
	daemons := filepath.Join(t.TempDir(), "daemons-own")
	if err := os.Mkdir(daemons, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(daemons, 0o700); err != nil {
		t.Fatal(err)
	}
	// What the pane did: its working directory renamed away, a symlink of its own in its place.
	if err := os.Symlink(daemons, working); err != nil {
		t.Fatal(err)
	}

	// The next launch of the issue. Whether it refuses or goes on is the runtime's to decide.
	_, _ = f.Spawn(context.Background(), spec)

	info, err := os.Stat(daemons)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Sys().(*syscall.Stat_t).Mode & 0o7777; mode != 0o700 {
		t.Errorf("a launch whose workspace %s is a symlink to %s made that directory %04o, from 0700: the pane user's group now writes in a directory of the daemon's own",
			working, daemons, mode)
	}
}
