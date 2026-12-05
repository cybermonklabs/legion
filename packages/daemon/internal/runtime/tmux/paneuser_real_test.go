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

// thePaneUserOfTheLiveRun is what a live run of the pane user gives this row: the second Unix
// user, the sudo the operator's rule admits, and the `legion` that rule names, which the Job
// sets as LEGION_TEST_PANE_USER, LEGION_TEST_SUDO and LEGION_TEST_LEGION. Neither CI nor the
// development pod sets any of them (the pod has no sudo and no second account), and the row
// then has nothing to run and skips.
//
// The three go together: the rule an operator writes admits one binary run as one user through
// one sudo (docs/deployment.md), so a run given any of them without the others would start a
// pane the rule refuses and read the refusal as a defect. Once any is set the row never skips
// again, because a switch that does not work is exactly what it is for.
func thePaneUserOfTheLiveRun(t *testing.T) (paneuser.Account, string, string) {
	t.Helper()
	name, sudo, legion := os.Getenv("LEGION_TEST_PANE_USER"), os.Getenv("LEGION_TEST_SUDO"), os.Getenv("LEGION_TEST_LEGION")
	if name == "" && sudo == "" && legion == "" {
		t.Skip("LEGION_TEST_PANE_USER, LEGION_TEST_SUDO and LEGION_TEST_LEGION are not set: a pane under a user of its own needs a second Unix account, the operator's sudo rule and the legion that rule admits")
	}
	if missing := unsetLiveVariables(name, sudo, legion); missing != "" {
		t.Fatalf("not set: %s. A pane under a user of its own needs all three of LEGION_TEST_PANE_USER, LEGION_TEST_SUDO and LEGION_TEST_LEGION", missing)
	}
	account, err := paneuser.Lookup(name)
	if err != nil {
		t.Fatalf("LEGION_TEST_PANE_USER names %s: %v", name, err)
	}
	for variable, path := range map[string]string{"LEGION_TEST_SUDO": sudo, "LEGION_TEST_LEGION": legion} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("%s is %s: %v", variable, path, err)
		}
		if !filepath.IsAbs(path) || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("%s is %s, which is no absolute executable file", variable, path)
		}
	}
	return account, sudo, legion
}

// unsetLiveVariables names the live run's variables that are not set, "" when all three are.
func unsetLiveVariables(name, sudo, legion string) string {
	var missing []string
	for _, variable := range []struct{ name, value string }{
		{"LEGION_TEST_PANE_USER", name}, {"LEGION_TEST_SUDO", sudo}, {"LEGION_TEST_LEGION", legion},
	} {
		if variable.value == "" {
			missing = append(missing, variable.name)
		}
	}
	return strings.Join(missing, ", ")
}

// A pane of a deployment that names a pane user runs as that user, through the operator's own
// sudo rule, on a real tmux server: the daemon opens the window as itself, the shell execs sudo,
// and the agent beneath it is the pane user's. What proves it is the report the Oh My Pi
// stand-in writes in its working directory once it has registered with the daemon — a file that
// belongs to whoever wrote it.
//
// Everything the pane reads is prepared as a boot prepares it (paneuser.PrepareStateDir and
// paneuser.Modes), and the rig's own directories are opened so that the second user can walk
// into them: a test's temporary directory belongs to the test's user alone.
func TestRealTmuxAPaneUnderThePaneUser(t *testing.T) {
	account, sudo, legion := thePaneUserOfTheLiveRun(t)
	modes := paneuser.ModesFor(account)
	r := newRig(t, func(o *Options) {
		var environ []string
		for name, value := range PaneUserEnvironment(o.Environ, account) {
			environ = append(environ, name+"="+value)
		}
		host, err := paneuser.NewSwitch(account, environ, sudo, legion)
		if err != nil {
			t.Fatalf("the switch of the pane user %s: %v", account.Name, err)
		}
		// The legion every word of this run hands sudo is the one the operator's rule admits
		// (LEGION_TEST_LEGION), and never the rig's own copy under a temporary directory: the
		// rule names one binary, and `sudo -u <pane user> -- <any other legion>` is refused
		// before the shim starts. It is built from this checkout, as the rig's copy is.
		o.Executable = func() (string, error) { return legion, nil }
		o.PaneUser = paneUserOf(t, account, host, sudo)
	})
	// The state directory, its secrets and the panes' own, each at the mode and group
	// paneuser.Modes gives it, as boot makes them.
	if err := paneuser.PrepareStateDir(r.stateDir, modes, StateDirLayout(r.stateDir), quietLog()); err != nil {
		t.Fatalf("prepare the state directory under the pane user: %v", err)
	}
	// The worker stream socket the pane's shim dials, which the daemon's own listener gives the
	// group at the listen (internal/stream); the rig's stub listener is this test's, so it is
	// given the same mode and group here.
	if err := modes.Apply(filepath.Join(r.dir, "stream.sock"), modes.Socket()); err != nil {
		t.Fatalf("give the worker stream socket to the pane user's group: %v", err)
	}
	// The rig's directory and the Oh My Pi stand-in the shim runs as the pane user, which the rig
	// builds into a directory of the test user's own (standins). The legion the rule admits is in
	// no directory of this test's: it stands at the path the operator's rule names, which both
	// users already reach (docs/deployment.md; /usr/local/bin/legion in
	// scripts/e2e/lib/pane-user-box.sh), so nothing here opens it.
	openToThePaneUser(t, r.dir)
	openToThePaneUser(t, filepath.Dir(r.omp))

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
	// the shim through sudo, which the daemon may not signal itself.
	if err := r.rt.Release(context.Background(), runtime.Known{Claim: loc.Claim, Locator: &loc}); err != nil {
		t.Errorf("Release the pane: %v", err)
	}
}

// openToThePaneUser gives dir, a directory of the test's own directly under the temporary
// directory testtmp.Dir or os.MkdirTemp placed it in, a mode the pane user can walk through. It
// is made the test user's alone, and the pane user is another user; it opens no file, only the way
// to the files whose own modes the launch wrote. The temporary directory above it is left as it
// is.
func openToThePaneUser(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o711); err != nil {
		t.Fatalf("open %s to the pane user: %v", dir, err)
	}
}
