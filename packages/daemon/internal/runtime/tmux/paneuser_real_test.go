package tmux

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// thePaneUserOfTheLiveRun is the second Unix user a live run of the pane user gives this test,
// and the sudo the operator's rule admits: LEGION_TEST_PANE_USER and LEGION_TEST_SUDO, which the
// Job of the live check sets and neither CI nor the development pod does (the pod has no sudo
// and no second account). Without them the row has nothing to run and skips; with them it never
// skips again, because a switch that does not work is exactly what this row is for.
func thePaneUserOfTheLiveRun(t *testing.T) (paneuser.Account, string) {
	t.Helper()
	name, sudo := os.Getenv("LEGION_TEST_PANE_USER"), os.Getenv("LEGION_TEST_SUDO")
	if name == "" && sudo == "" {
		t.Skip("LEGION_TEST_PANE_USER and LEGION_TEST_SUDO are not set: a pane under a user of its own needs a second Unix account and the operator's sudo rule")
	}
	if name == "" || sudo == "" {
		t.Fatalf("LEGION_TEST_PANE_USER is %q and LEGION_TEST_SUDO is %q: a pane under a user of its own needs both", name, sudo)
	}
	account, err := paneuser.Lookup(name)
	if err != nil {
		t.Fatalf("LEGION_TEST_PANE_USER names %s: %v", name, err)
	}
	return account, sudo
}

// A pane of a deployment that names a pane user runs as that user, through the operator's own
// sudo rule, on a real tmux server: the daemon opens the window as itself, the shell execs sudo,
// and the agent beneath it is the pane user's. What proves it is the report the Oh My Pi
// stand-in writes in its working directory once it has registered with the daemon — a file that
// belongs to whoever wrote it.
//
// Everything the pane reads is prepared as a boot prepares it (paneuser.PrepareStateDir and the
// modes of decision D14), and the directories above the rig's own are opened so that the second
// user can walk down to them: a test's temporary tree belongs to the test's user alone.
func TestRealTmuxAPaneUnderThePaneUser(t *testing.T) {
	account, sudo := thePaneUserOfTheLiveRun(t)
	if _, err := os.Stat(sudo); err != nil {
		t.Fatalf("LEGION_TEST_SUDO is %s: %v", sudo, err)
	}
	modes := paneuser.ModesFor(account)
	r := newRig(t, func(o *Options) {
		legion, err := o.Executable()
		if err != nil {
			t.Fatalf("the stand-in legion: %v", err)
		}
		var environ []string
		for name, value := range PaneUserEnvironment(o.Environ, o.StateDir, account) {
			environ = append(environ, name+"="+value)
		}
		host, err := paneuser.NewSwitch(account, environ, sudo, legion)
		if err != nil {
			t.Fatalf("the switch of the pane user %s: %v", account.Name, err)
		}
		o.PaneUser, o.PaneSudo, o.PaneSwitch = account, sudo, host
	})
	// The state directory, its secrets and the panes' own, each at the mode and group the table
	// of decision D14 gives it, as boot makes them.
	if err := paneuser.PrepareStateDir(r.stateDir, modes); err != nil {
		t.Fatalf("prepare the state directory under the pane user: %v", err)
	}
	// The worker stream socket the pane's shim dials, which the daemon's own listener gives the
	// group at the listen (internal/stream); the rig's stub listener is this test's, so it is
	// given the same mode and group here.
	if err := modes.Apply(filepath.Join(r.dir, "stream.sock"), modes.Socket()); err != nil {
		t.Fatalf("give the worker stream socket to the pane user's group: %v", err)
	}
	openTheWayDown(t, r.dir)
	openTheWayDown(t, filepath.Dir(r.legion))

	spec := r.spec("LEGION-8", "LEGION-8", claim.RoleTester)
	loc, err := r.rt.Spawn(testwait.Context(t), spec)
	if err != nil {
		t.Fatalf("Spawn under the pane user %s: %v", account.Name, err)
	}
	// The report the agent wrote in its own working directory: the file belongs to whoever wrote
	// it, which is the whole question this row asks.
	omp := descendant(t, panePid(t, loc), "omp")
	report := readReport(t, r.workspace(spec.Issue), omp)
	written := filepath.Join(r.workspace(spec.Issue), fmt.Sprintf("standin-%d.json", omp))
	info, err := os.Stat(written)
	if err != nil {
		t.Fatalf("the agent's own report: %v", err)
	}
	if uid := int(info.Sys().(*syscall.Stat_t).Uid); uid != account.UID {
		t.Errorf("the agent wrote %s as uid %d, want the pane user %s (uid %d): the pane did not switch user", written, uid, account.Name, account.UID)
	}
	if got := report["claimToken"]; got != string(spec.Claim) {
		t.Errorf("the agent registered as %v, want the claim %s", got, spec.Claim)
	}
	// The pane is ended as the daemon ends one: the kernel's SIGHUP on the closed pty reaches
	// the shim through sudo, which the daemon may not signal itself (decision D18).
	if err := r.rt.Release(context.Background(), runtime.Known{Claim: loc.Claim, Locator: &loc}); err != nil {
		t.Errorf("Release the pane: %v", err)
	}
}

// openTheWayDown gives every directory from the temporary root down to dir a mode the pane user
// can walk through. Go's t.TempDir makes its tree the test user's own, and the pane user is
// another user; it opens no file, only the way to the files whose own modes the launch wrote.
func openTheWayDown(t *testing.T, dir string) {
	t.Helper()
	root := os.TempDir()
	for at := dir; strings.HasPrefix(at, root) && at != root; at = filepath.Dir(at) {
		if err := os.Chmod(at, 0o711); err != nil {
			t.Fatalf("open %s to the pane user: %v", at, err)
		}
	}
}
