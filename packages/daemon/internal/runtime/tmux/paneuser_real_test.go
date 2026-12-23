package tmux

import (
	"context"
	"encoding/json"
	"errors"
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

func TestGitHubLaunchKeyModeWithPaneUser(t *testing.T) {
	t.Parallel()
	account := thisAccount(t)
	r := &Runtime{stateDir: t.TempDir(), pane: paneUserOf(t, account, &recordingSwitch{}, "")}
	path := enrollFixtureGitHubLaunch(t, r)
	checkGitHubLaunchKeyMode(t, path, account)
}

func TestGitHubLaunchKeyDoesNotOverwriteExistingEnrollment(t *testing.T) {
	t.Parallel()
	account := thisAccount(t)
	r := &Runtime{stateDir: t.TempDir(), pane: paneUserOf(t, account, &recordingSwitch{}, "")}
	path := enrollFixtureGitHubLaunch(t, r)
	if _, _, err := r.enrollGitHubLaunch(t.Context(), testSpec()); err == nil {
		t.Fatal("enrollment succeeded despite an existing launch key")
	}
	checkGitHubLaunchKeyMode(t, path, account)
}

func TestRealPaneUserReadsGitHubLaunchKey(t *testing.T) {
	t.Parallel()
	account, sudo, legion := thePaneUserOfTheLiveRun(t)
	if account.UID == os.Geteuid() {
		t.Fatal("the real pane user fixture must use a different Unix UID")
	}
	var environ []string
	for name, value := range PaneUserEnvironment(os.Environ(), account) {
		environ = append(environ, name+"="+value)
	}
	host, err := paneuser.NewSwitch(account, environ, sudo, legion)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "legion-launch-key-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	openToThePaneUser(t, dir)
	r := &Runtime{stateDir: filepath.Join(dir, "state"), pane: paneUserOf(t, account, host, sudo)}
	if err := paneuser.PrepareStateDir(r.stateDir, r.pane.Modes(), StateDirLayout(r.stateDir), quietLog()); err != nil {
		t.Fatal(err)
	}
	path := enrollFixtureGitHubLaunch(t, r)
	checkGitHubLaunchKeyMode(t, path, account)
	var read paneuser.CanReadAnswer
	err = host.Host(t.Context(), paneuser.OpCanRead, paneuser.CanReadRequest{Paths: []string{path}}, func(line []byte) error {
		return json.Unmarshal(line, &read)
	})
	if err != nil || read.Path != path || !read.Readable {
		t.Fatalf("pane UID %d could not read the launch key: %+v, %v", account.UID, read, err)
	}
	if os.Geteuid() != 0 {
		if _, err := os.ReadFile(path); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("the daemon UID is not the owner but opening the key returned %v, want permission denied", err)
		}
	}
}

func enrollFixtureGitHubLaunch(t *testing.T, r *Runtime) string {
	t.Helper()
	r.githubSession = &GitHubSession{
		BrokerURL: "https://broker.example", Binary: "/opt/agent-secrets",
		Enroll: func(context.Context, string, int64) (string, []byte, error) {
			return "01234567-89ab-4cde-8123-0123456789ab", []byte("pane-key-fixture"), nil
		},
		Revoke: func(context.Context, string) error { return nil },
	}
	id, path, err := r.enrollGitHubLaunch(t.Context(), testSpec())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.endGitHubLaunch(t.Context(), id); err != nil {
			t.Error(err)
		}
	})
	return path
}

func checkGitHubLaunchKeyMode(t *testing.T, path string, account paneuser.Account) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if uid := int(info.Sys().(*syscall.Stat_t).Uid); !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || uid != account.UID {
		t.Errorf("launch key mode %v, UID %d, want a regular file with 0600 and UID %d", info.Mode(), uid, account.UID)
	}
	parent, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	owner := parent.Sys().(*syscall.Stat_t)
	if !parent.IsDir() || parent.Mode().Perm()&0o007 != 0 || int(owner.Uid) != os.Geteuid() || int(owner.Gid) != account.GID {
		t.Errorf("key directory mode %v, UID %d, GID %d, want no other access, daemon UID and pane GID", parent.Mode(), owner.Uid, owner.Gid)
	}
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
	t.Parallel()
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

// livePaneUser is the change of a rig's runtime that runs its panes as account through the
// operator's real sudo rule and the legion that rule names, as the runtime of
// TestRealTmuxAPaneUnderThePaneUser does.
func livePaneUser(t *testing.T, account paneuser.Account, sudo, legion string) func(*Options) {
	return func(o *Options) {
		var environ []string
		for name, value := range PaneUserEnvironment(o.Environ, account) {
			environ = append(environ, name+"="+value)
		}
		host, err := paneuser.NewSwitch(account, environ, sudo, legion)
		if err != nil {
			t.Fatalf("the switch of the pane user %s: %v", account.Name, err)
		}
		o.Executable = func() (string, error) { return legion, nil }
		o.PaneUser = paneUserOf(t, account, host, sudo)
	}
}

// A deployment that enables runtime.tmux.pane_user over panes an earlier daemon of the same
// release started as its own user, whose claims registered the current contract: the pane the
// daemon's own user started, with the very legion the sudo rule names, is read from the kernel to
// run its worker shim as the daemon's user and not the pane user, and the boot's reconciliation
// stops it; its process ends, its claim's hello is held, and one sweep reports it Gone and
// Displaced. The claim's machine answers that by resuming the same claim on its recorded session
// after the ended incarnation, charging nothing (supervise's
// TestAProcessEndedWithAPodTheDaemonReplacedIsRelaunchedChargingNothing), and this row makes the
// resume the machine makes: the session the daemon-user agent kept, which the pane user cannot
// read, is carried through the real helper into the pane user's own sessions directory, and the
// agent resumed from it runs as the pane user and registers as the same session. That pane runs
// through the real sudo rule, whose root process may stay sudo with the daemon's real uid; a
// runtime built again over the same configuration, as a restart builds it, finds it Uncertain
// and holds its hello until its reconciliation reads it as the pane user's, then keeps it running
// and accepts its hello.
func TestRealTmuxPaneUserCutoverReplacesADaemonUserPane(t *testing.T) {
	t.Parallel()
	account, sudo, legion := thePaneUserOfTheLiveRun(t)
	ctx := testwait.Context(t)
	r := newRig(t, func(o *Options) { o.Executable = func() (string, error) { return legion, nil } })
	old := r.spec("LEGION-9", "LEGION-9", claim.RoleTester)
	work := r.workspace(old.Issue)
	before, err := r.rt.Spawn(ctx, old)
	if err != nil {
		t.Fatalf("Spawn as the daemon's own user: %v", err)
	}
	registration := r.daemon.awaitReady(t, old.BootToken)
	if uid := reportOwner(t, work, descendant(t, panePid(t, before), "omp")); uid != os.Getuid() {
		t.Fatalf("the agent before the cutover wrote its report as uid %d, want the daemon's own uid %d", uid, os.Getuid())
	}
	recorded, err := parseIncarnation(before.Incarnation)
	if err != nil {
		t.Fatal(err)
	}

	// The boot under the pane user: its state directory and worker stream socket at the modes and
	// group paneuser.Modes gives them, and the rig's directories open for the pane user to walk.
	modes := paneuser.ModesFor(account)
	if err := paneuser.PrepareStateDir(r.stateDir, modes, StateDirLayout(r.stateDir), quietLog()); err != nil {
		t.Fatalf("prepare the state directory under the pane user: %v", err)
	}
	if err := modes.Apply(filepath.Join(r.dir, "stream.sock"), modes.Socket()); err != nil {
		t.Fatalf("give the worker stream socket to the pane user's group: %v", err)
	}
	openToThePaneUser(t, r.dir)
	openToThePaneUser(t, filepath.Dir(r.omp))
	cutover := r.newRuntime(livePaneUser(t, account, sudo, legion))

	// The stand-in keeps its session in its working directory, where no Oh My Pi keeps one. The
	// daemon-user agent's Oh My Pi kept it in this daemon's own user's sessions directory, named as
	// Oh My Pi names a session, and the claim records that file with the session's id; the row
	// writes it there, as the daemon's own user, holding what the stand-in reads as its session.
	daemons, err := cutover.sessionsOfTheDaemonsOwnPanes(old.Claim, work)
	if err != nil || len(daemons) == 0 {
		t.Fatalf("this daemon's own panes' sessions directories = (%v, %v), want at least one", daemons, err)
	}
	session := filepath.Join(daemons[len(daemons)-1].Dir, "--legion-cutover--", "2026-12-12T06-00-00-000Z_"+registration.SessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(session), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(session, []byte(registration.SessionID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := cutover.ReconcileOrphans(ctx, []runtime.Known{{Claim: before.Claim, Locator: &before}}, 0); err != nil {
		t.Fatalf("the reconciliation under the pane user over the daemon-user pane: %v", err)
	}
	testwait.Until(t, "the daemon-user pane's process to end", paced(costlyPace, func() (bool, bool) {
		ticks, alive, err := cutover.startTicks(recorded.pid)
		ended := err == nil && (!alive || ticks != recorded.ticks)
		return ended, ended
	}))
	if err := cutover.CheckPaneUserHello(before.Claim); err == nil {
		t.Error("the hello of the replaced daemon-user pane's claim is accepted before its relaunch")
	}
	out := make(chan runtime.Observation, 4)
	if !cutover.sweep(ctx, out) {
		t.Fatal("the sweep ended before it finished")
	}
	close(out)
	var reported []runtime.Observation
	for obs := range out {
		reported = append(reported, obs)
	}
	if len(reported) != 1 || reported[0].Locator.Incarnation != before.Incarnation || reported[0].Kind != runtime.Gone || !reported[0].Displaced {
		t.Fatalf("the sweep after the cutover reported %+v, want the daemon-user pane Gone and Displaced once", reported)
	}

	resumed := r.spec("LEGION-9", "LEGION-9", claim.RoleTester)
	resumed.ResumeSessionFile, resumed.ResumeSessionID = session, registration.SessionID
	after, err := cutover.Resume(ctx, &before, resumed)
	if err != nil {
		t.Fatalf("Resume of the replaced claim on its recorded session under the pane user %s: %v", account.Name, err)
	}
	if after.Claim != before.Claim || after.Incarnation == before.Incarnation {
		t.Fatalf("the resume answered %+v, want a new incarnation of the claim %s", after, before.Claim)
	}
	if again := r.daemon.awaitReady(t, resumed.BootToken); again.SessionID != registration.SessionID {
		t.Errorf("the resumed agent registered as session %s, want the daemon-user agent's %s", again.SessionID, registration.SessionID)
	}
	omp := descendant(t, panePid(t, after), "omp")
	report := readReport(t, work, omp)
	if report["resumed"] != true || report["claimToken"] != string(before.Claim) {
		t.Errorf("the agent after the cutover reported resumed %v as claim %v, want resumed as %s", report["resumed"], report["claimToken"], before.Claim)
	}
	if carried, _ := report["sessionFile"].(string); carried == session || !strings.HasSuffix(carried, filepath.Base(session)) {
		t.Errorf("the agent after the cutover resumed %q, want the copy of %s carried into the pane user's own sessions directory", carried, session)
	}
	if uid := reportOwner(t, work, omp); uid != account.UID {
		t.Errorf("the agent after the cutover wrote its report as uid %d, want the pane user %s (uid %d)", uid, account.Name, account.UID)
	}
	if err := cutover.CheckPaneUserHello(after.Claim); err != nil {
		t.Errorf("the hello of the claim this runtime resumed under the pane user = %v, want it accepted", err)
	}
	if obs, err := cutover.Probe(ctx, after); err != nil || obs.Kind != runtime.Alive {
		t.Errorf("the probe of the resumed pane = (%+v, %v), want it alive", obs, err)
	}

	restarted := r.newRuntime(livePaneUser(t, account, sudo, legion))
	if obs, err := restarted.Probe(ctx, after); err != nil || obs.Kind != runtime.Uncertain {
		t.Errorf("the probe of the pane-user pane before the restart's reconciliation = (%+v, %v), want Uncertain", obs, err)
	}
	if err := restarted.CheckPaneUserHello(after.Claim); err == nil {
		t.Error("the hello of the pane-user pane is accepted before the restart's reconciliation read its user")
	}
	if err := restarted.ReconcileOrphans(ctx, []runtime.Known{{Claim: after.Claim, Locator: &after}}, 0); err != nil {
		t.Fatalf("the reconciliation of a restart over the pane-user pane: %v", err)
	}
	if err := restarted.CheckPaneUserHello(after.Claim); err != nil {
		t.Errorf("the hello of the pane-user pane after the restart = %v, want it accepted", err)
	}
	if obs, err := restarted.Probe(ctx, after); err != nil || obs.Kind != runtime.Alive {
		t.Errorf("the probe of the pane-user pane after the restart = (%+v, %v), want it alive: pid %d is not to be replaced", obs, err, panePid(t, after))
	}
	if err := restarted.Release(context.Background(), runtime.Known{Claim: after.Claim, Locator: &after}); err != nil {
		t.Errorf("Release the pane-user pane: %v", err)
	}
}

// reportOwner is the uid that owns the report the Oh My Pi stand-in pid wrote in work once it
// registered, waiting for the report as readReport does: the file belongs to whoever wrote it.
func reportOwner(t *testing.T, work string, pid int) int {
	t.Helper()
	readReport(t, work, pid)
	written := filepath.Join(work, fmt.Sprintf("standin-%d.json", pid))
	info, err := os.Stat(written)
	if err != nil {
		t.Fatalf("the agent's own report: %v", err)
	}
	return int(info.Sys().(*syscall.Stat_t).Uid)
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
