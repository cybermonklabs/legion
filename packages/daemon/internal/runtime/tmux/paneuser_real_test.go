package tmux

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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

// The pane of a role that the daemon's acp_roles names runs the role's launcher. Under runtime.tmux.pane_user the
// launcher runs as the pane user under the operator's sudo rule and makes its private directory below /tmp as that
// user, since the pane gives it no --private-dir and the pane user's environment has no TMPDIR. A stop
// ends the launcher, its agent and the agent's background job in a session of its own, and the launcher removes
// that directory. The daemon's environment names Go and bun caches in a directory that only the daemon user may
// enter, as a daemon whose caches lie in its home does; the launcher starts all the same.
func TestRealTmuxALauncherPaneUnderThePaneUser(t *testing.T) {
	t.Parallel()
	account, sudo, legion := thePaneUserOfTheLiveRun(t)
	modes := paneuser.ModesFor(account)
	daemonHome := t.TempDir()
	if err := os.Chmod(daemonHome, 0o700); err != nil {
		t.Fatal(err)
	}
	caches := func(o *Options) {
		o.Environ = append(slices.Clip(o.Environ), "GOCACHE="+filepath.Join(daemonHome, ".cache", "go-build"),
			"GOMODCACHE="+filepath.Join(daemonHome, "go", "pkg", "mod"), "BUN_INSTALL_CACHE_DIR="+filepath.Join(daemonHome, ".bun", "install", "cache"))
	}
	var l *launcherPaneRig
	l = newLauncherPaneRig(t, caches, livePaneUser(t, account, sudo, legion), func(o *Options) {
		o.ProvisionTask = func(_ context.Context, _ string, _ ghrepo.Repository, _ string, task runtime.TaskWorktree) (string, error) {
			return l.taskDir(task.Name), modes.MakeDir(l.taskDir(task.Name), modes.Dir())
		}
	})
	if err := paneuser.PrepareStateDir(l.stateDir, modes, StateDirLayout(l.stateDir), quietLog()); err != nil {
		t.Fatalf("prepare the state directory under the pane user: %v", err)
	}
	if err := modes.Apply(l.socket, modes.Socket()); err != nil {
		t.Fatalf("give the launchers' socket to the pane user's group: %v", err)
	}
	if err := os.Chmod(filepath.Join(l.dir, "adapter"), 0o755); err != nil {
		t.Fatalf("open the adapter to the pane user: %v", err)
	}
	openToThePaneUser(t, l.dir)

	before := launcherPrivateDirs(t)
	ctx := testwait.Context(t)
	spec := l.agentSpec("LEGION-27")
	loc, err := l.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatalf("Spawn of an agent of a launcher under the pane user %s: %v", account.Name, err)
	}
	job, lines := l.writer(t, spec)
	pane := panePid(t, loc)
	launcher := descendant(t, pane, "legion")
	if uid := procUID(t, launcher); uid != account.UID {
		t.Errorf("the launcher of the pane, pid %d, runs as uid %d, want the pane user %s (uid %d): the sudo rule did not switch it", launcher, uid, account.Name, account.UID)
	}
	if info, err := os.Stat(l.writes(spec)); err != nil {
		t.Errorf("the background job's file: %v", err)
	} else if uid := int(info.Sys().(*syscall.Stat_t).Uid); uid != account.UID {
		t.Errorf("the agent's background job wrote %s as uid %d, want the pane user %s (uid %d)", l.writes(spec), uid, account.Name, account.UID)
	}
	var made []string
	for dir, uid := range launcherPrivateDirs(t) {
		if _, old := before[dir]; !old && uid == account.UID {
			made = append(made, dir)
		}
	}
	if len(made) != 1 {
		t.Fatalf("the pane user %s made %d private directories of a launcher below /tmp (%v), want one", account.Name, len(made), made)
	}
	processes := paneProcesses(t, l.rt, pane)
	if ticks, alive, err := l.rt.startTicks(job); err == nil && alive {
		processes[job] = ticks
	}

	began := time.Now()
	if err := l.rt.Stop(ctx, loc); err != nil {
		t.Fatalf("Stop of the launcher's pane under the pane user: %v", err)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the stop took %s, want at most 10s", took)
	}
	for pid, ticks := range processes {
		if now, alive, err := l.rt.startTicks(pid); err == nil && alive && now == ticks {
			t.Errorf("the process %d of the pane (%s) still runs after the stop returned", pid, strings.Join(procCmdline(pid), " "))
		}
	}
	after := lines()
	time.Sleep(200 * time.Millisecond)
	if now := lines(); now != after {
		t.Errorf("the background job wrote %d lines after the stop returned", now-after)
	}
	if _, err := os.Lstat(made[0]); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the launcher's private directory %s is still there after the stop (%v)", made[0], err)
	}
}

// launcherPrivateDirs is each private directory of a launcher below /tmp, with the uid of its owner.
func launcherPrivateDirs(t *testing.T) map[string]int {
	t.Helper()
	found, err := filepath.Glob("/tmp/legion-launcher-*")
	if err != nil {
		t.Fatal(err)
	}
	dirs := map[string]int{}
	for _, dir := range found {
		if info, err := os.Lstat(dir); err == nil && info.IsDir() {
			dirs[dir] = int(info.Sys().(*syscall.Stat_t).Uid)
		}
	}
	return dirs
}

// procUID is the real uid of a process that runs.
func procUID(t *testing.T, pid int) int {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		t.Fatalf("the status of pid %d: %v", pid, err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if rest, ok := strings.CutPrefix(line, "Uid:"); ok {
			if fields := strings.Fields(rest); len(fields) > 0 {
				if uid, err := strconv.Atoi(fields[0]); err == nil {
					return uid
				}
			}
		}
	}
	t.Fatalf("the status of pid %d names no uid", pid)
	return -1
}

// paneProcesses is each process of a pane that runs, with its start time: the pane's own process and every one
// below it.
func paneProcesses(t *testing.T, rt *Runtime, root int) map[int]uint64 {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	children := map[int][]int{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			continue
		}
		fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
		if len(fields) < 2 {
			continue
		}
		if ppid, err := strconv.Atoi(fields[1]); err == nil {
			children[ppid] = append(children[ppid], pid)
		}
	}
	processes := map[int]uint64{}
	for queue := []int{root}; len(queue) > 0; queue = queue[1:] {
		pid := queue[0]
		if ticks, alive, err := rt.startTicks(pid); err == nil && alive {
			processes[pid] = ticks
		}
		queue = append(queue, children[pid]...)
	}
	return processes
}
