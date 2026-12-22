package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

// The helper takes the lock of a shared clone across processes as the clone's owner, after the
// daemon's store lock, and waits for it no longer than the act's deadline. Through the daemon's
// real switch, a removal of a workspace whose clone's git directory another process holds
// flocked fails once its context ends: its error is that deadline, and it names the clone's git
// directory and its flock. The workspace is still there, since the removal took nothing of the
// clone's without that lock. Once the flock is let go, the same removal takes the workspace away.
// The daemon's end of the act holds its in-process store lock alone (daemon.PaneAnswers.Store),
// as a daemon under a pane user does (internal/daemon's
// TestAPaneHoldingAClonesFlockHoldsNoThreadOfTheDaemon).
//
// The holder is this test process, through an open file of the clone's git directory of its own:
// a flock excludes per open file, so it stands for a pane's process. The helper is who
// paneUserForTheSwitch says, and under the Job's sudo the clone is the pane user's, which this
// test's user reads through the group the clone is shared with: an open or a flock of the git
// directory that fails fails the row, since a row that held no flock would read nothing.
func TestTheRealSwitchEndsAWaitForAHeldClonesLockAtTheActsDeadline(t *testing.T) {
	t.Parallel()
	account, sudo, legion := paneUserForTheSwitch(t)
	// One directory for everything the row writes, which the helper must be able to walk into:
	// testtmp.Dir makes it 0700, the test user's own, and under the Job's sudo the helper is
	// another user. Nothing under it is a socket, so it asks for no room.
	under := testtmp.Dir(t, "")
	if err := os.Chmod(under, 0o755); err != nil {
		t.Fatal(err)
	}
	var environ []string
	for name, value := range tmux.PaneUserEnvironment([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, account) {
		environ = append(environ, name+"="+value)
	}
	if sudo == "" {
		environ = append(environ, testMainEnv+"=1")
	}
	environ = append(environ, legionCopyEnviron()...)
	rig := newPaneWorkspaceRig(t, under, account, sudo, legion, environ, false)
	// Under the Job's sudo the row leaves a clone and a workspace of the pane user's in this
	// test's directory, which testtmp.Dir's removal, run as this test's user, cannot take apart.
	if sudo != "" {
		t.Cleanup(func() { openThePaneUsersTrees(t, rig.host, account, under) })
	}
	if _, err := rig.provision(t, daemon.PaneAnswers{Store: &sync.Mutex{}, Token: rig.mint}); err != nil {
		t.Fatalf("the provision that makes the shared clone: %v", err)
	}

	gitDir := filepath.Join(rig.located.Clone, ".git")
	held, err := unix.Open(gitDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open the clone's git directory %s, whose flock the row holds as a pane would: %v", gitDir, err)
	}
	letGo := sync.OnceFunc(func() { _ = unix.Close(held) })
	defer letGo()
	if err := unix.Flock(held, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatalf("flock the clone's git directory %s as a pane would: %v", gitDir, err)
	}

	remove := func(ctx context.Context) error {
		_, err := daemon.PaneAct(ctx, rig.host, paneuser.OpWorkspace,
			paneuser.WorkspaceRequest{Act: paneuser.ActRemoveIssue, Tools: rig.tools, Workspace: rig.at()},
			daemon.PaneAnswers{Store: &sync.Mutex{}})
		return err
	}
	ctx, stop := context.WithTimeout(t.Context(), 2*time.Second)
	err = remove(ctx)
	stop()
	t.Logf("the removal while the clone's flock was held answered: %v", err)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the removal while the clone's flock was held answered %v, want the end of its context", err)
	}
	if err == nil || !strings.Contains(err.Error(), gitDir) || !strings.Contains(err.Error(), "flock") {
		t.Errorf("the removal answered %v, want an error that names the clone's git directory %s and its flock", err, gitDir)
	}
	if _, err := os.Stat(rig.located.Dir); err != nil {
		t.Errorf("the workspace %s after the removal that waited for the clone's lock: %v, want it still there", rig.located.Dir, err)
	}

	letGo()
	if err := remove(t.Context()); err != nil {
		t.Fatalf("the removal once the clone's flock was let go: %v", err)
	}
	if _, err := os.Stat(rig.located.Dir); !os.IsNotExist(err) {
		t.Errorf("the workspace %s is still there after the removal: %v", rig.located.Dir, err)
	}
}
