package tmux

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
)

func TestALaunchUnderAPaneUserChangesNothingAPaneUsersSymlinkLeadsTo(t *testing.T) {
	t.Parallel()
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
	spec.Repository, spec.DefaultBranch = ghrepo.Repository{}, ""
	working, err := WorkspaceDir(stateDir, spec.Repository, spec.Issue)
	if err != nil {
		t.Fatal(err)
	}
	daemons := filepath.Join(t.TempDir(), "daemons-own")
	if err := os.Mkdir(daemons, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(daemons, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(daemons, working); err != nil {
		t.Fatal(err)
	}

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
