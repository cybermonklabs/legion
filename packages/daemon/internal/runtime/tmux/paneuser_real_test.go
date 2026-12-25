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
		o.Executable = func() (string, error) { return legion, nil }
		o.PaneUser = paneUserOf(t, account, host, sudo)
	})
	if err := paneuser.PrepareStateDir(r.stateDir, modes, StateDirLayout(r.stateDir), quietLog()); err != nil {
		t.Fatalf("prepare the state directory under the pane user: %v", err)
	}
	if err := modes.Apply(filepath.Join(r.dir, "stream.sock"), modes.Socket()); err != nil {
		t.Fatalf("give the worker stream socket to the pane user's group: %v", err)
	}
	openToThePaneUser(t, r.dir)
	openToThePaneUser(t, filepath.Dir(r.omp))

	spec := r.spec("LEGION-8", "LEGION-8", claim.RoleTester)
	loc, err := r.rt.Spawn(testwait.Context(t), spec)
	if err != nil {
		t.Fatalf("Spawn under the pane user %s: %v", account.Name, err)
	}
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
	if err := r.rt.Release(context.Background(), runtime.Known{Claim: loc.Claim, Locator: &loc}); err != nil {
		t.Errorf("Release the pane: %v", err)
	}
}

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

func openToThePaneUser(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o711); err != nil {
		t.Fatalf("open %s to the pane user: %v", dir, err)
	}
}
