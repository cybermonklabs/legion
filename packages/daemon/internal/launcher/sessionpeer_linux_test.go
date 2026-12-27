//go:build linux

package launcher

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

func init() {
	actAsPreload = preloadStandIn
}

func preloadStandIn() error {
	if !slices.Contains(strings.Fields(os.Getenv(shimwire.BunOptionsVariable)), "--preload="+AgentPreloadModule) ||
		os.Getenv(shimwire.NotDumpableParentVariable) != strconv.Itoa(os.Getppid()) {
		return nil
	}
	if err := makeNotDumpable(); err != nil {
		return err
	}
	return traceableByAny()
}

func makeNotDumpable() error {
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("prctl(PR_SET_DUMPABLE, 0): %w", err)
	}
	if dumpable, err := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0); err != nil || dumpable != 0 {
		return fmt.Errorf("prctl(PR_GET_DUMPABLE) read %d (%v) after prctl(PR_SET_DUMPABLE, 0)", dumpable, err)
	}
	return nil
}

func traceableByAny() error {
	err := unix.Prctl(unix.PR_SET_PTRACER, unix.PR_SET_PTRACER_ANY, 0, 0, 0)
	if errors.Is(err, unix.EINVAL) {
		if _, statErr := os.Stat("/proc/sys/kernel/yama"); errors.Is(statErr, fs.ErrNotExist) {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("prctl(PR_SET_PTRACER, PR_SET_PTRACER_ANY): %w", err)
	}
	return nil
}

func TestAMicroVMRolesNonDumpableAgentRefusesItsOwnCommands(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "dumpable"})
	requireReadings(t, report, output, []reading{
		{"agent-a dumpable", "0", "role A's agent made itself not dumpable, as its preload makes it"},
		{"agent-a-command uid", strconv.Itoa(roleUID), "the agent's command runs as the role's own uid in the agent's user namespace"},
		{"agent-a-command seize", "EPERM", "the agent that is not dumpable refuses its command a ptrace attach"},
		{"agent-a-command getfd", "EPERM", "the agent that is not dumpable refuses its command its descriptors"},
		{"agent-b dumpable", "1", "role B's agent, the control, stays dumpable"},
		{"agent-b-command uid", strconv.Itoa(roleUID), "the agent's command runs as the role's own uid in the agent's user namespace"},
		{"agent-b-command seize", "attached", "a dumpable agent's command attaches to it, so role A's refusal is its dumpability's"},
		{"agent-b-command mem", "opened", "a dumpable agent's command opens its memory, so role A's refusal is its dumpability's"},
		{"agent-b-command getfd", "taken", "a dumpable agent's command takes its descriptor, so role A's refusal is its dumpability's"},
		{"stage-a status", "0", "role A's agent ended as it should"},
		{"stage-b status", "0", "role B's agent ended as it should"},
	})
	if got := report["agent-a-command mem"]; got != "EACCES" && got != "EPERM" {
		t.Errorf("agent-a-command mem = %q, want EACCES or EPERM: the agent that is not dumpable refuses its command its memory\n%s", got, output)
	}
}

func (s *microVMStage) dumpable() error {
	for _, role := range []struct {
		name        string
		notDumpable bool
	}{{"a", true}, {"b", false}} {
		user, err := s.run("stage-"+role.name, role.name, 1, microVMAgentPlan{Case: "dumpable", Label: "agent-" + role.name, NotDumpable: role.notDumpable})
		if err != nil {
			return err
		}
		if user != nil {
			_ = user.Close()
		}
	}
	return nil
}

func standAsAgentOfItsCommand(t *testing.T, plan microVMAgentPlan, say func(key, value string)) error {
	if plan.NotDumpable {
		if err := makeNotDumpable(); err != nil {
			return err
		}
	}
	if err := traceableByAny(); err != nil {
		return err
	}
	dumpable, err := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0)
	if err != nil {
		return fmt.Errorf("prctl(PR_GET_DUMPABLE): %w", err)
	}
	say("dumpable", strconv.Itoa(dumpable))
	return runProbeOf(t, microVMProbe{Label: plan.Label + "-command", Act: os.Getpid()})
}

func actAs(label string, pid int) {
	fmt.Printf("%s uid=%d\n", label, os.Getuid())
	fmt.Printf("%s seize=%s\n", label, seized(pid))
	fmt.Printf("%s mem=%s\n", label, opened(filepath.Join("/proc", strconv.Itoa(pid), "mem")))
	fmt.Printf("%s getfd=%s\n", label, tookDescriptor(pid, 1))
}

func tookDescriptor(pid, fd int) string {
	pidfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return "pidfd_open " + errnoName(err)
	}
	defer func() { _ = unix.Close(pidfd) }()
	taken, err := unix.PidfdGetfd(pidfd, fd, 0)
	if err != nil {
		return errnoName(err)
	}
	_ = unix.Close(taken)
	return "taken"
}

func TestAMicroVMSessionPeerRefusesADumpableAgentNamingWhatItRead(t *testing.T) {
	t.Parallel()
	r := newPeerRig(t)
	dir := filepath.Join(r.pod.proc, strconv.Itoa(peerAgent))
	status := filepath.Join(dir, "status")
	r.pod.writeWhole(status, "Name:\tomp\nState:\tS (sleeping)\nThreads:\t1\n")
	owner := os.Getuid()
	if err := r.check(t).admit(sessionproxy.Peer{PID: peerAgent}); err != nil {
		t.Fatalf("a gVisor pod's check refused the dumpable agent: %v", err)
	}
	r.manager.cfg.MicroVM = true
	check := r.check(t)
	want := fmt.Sprintf("the agent of generation 4, pid %d, is still dumpable: %s is owned by uid %d and %s by uid %d,"+
		" where a process that is not dumpable has its status owned by root: a process of the role could then act as the agent"+
		" and use its connection to the session database", peerAgent, status, owner, dir, owner)
	if err := check.admit(sessionproxy.Peer{PID: peerAgent}); err == nil || err.Error() != want {
		t.Fatalf("a microVM pod's check answered the dumpable agent %v; want %q", err, want)
	}
	if err := check.admit(sessionproxy.Peer{PID: os.Getpid()}); err != nil {
		t.Fatalf("the launcher was refused: %v", err)
	}
	notOwn := "/"
	other, err := ownerOf(notOwn)
	if err != nil {
		t.Fatal(err)
	}
	if int(other) == owner {
		notOwn = filepath.Join(t.TempDir(), "status")
		if err := os.WriteFile(notOwn, nil, 0o444); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(notOwn, 65534, -1); err != nil {
			skipOutsideCI(t, "the test runs as uid %d, which owns /, and cannot give a file away to uid 65534: %v", owner, err)
		}
		other = 65534
	}
	if err := os.Remove(status); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(notOwn, status); err != nil {
		t.Fatal(err)
	}
	if err := check.admit(sessionproxy.Peer{PID: peerAgent}); err != nil {
		t.Fatalf("the agent whose status is owned by uid %d, not its own %d, was refused: %v", other, owner, err)
	}
}

func TestARealMicroVMRolesAgentIsAdmittedAndItsChildIsRefused(t *testing.T) {
	t.Parallel()
	if !inMicroVMStage(t) {
		return
	}
	g := startPeerGeneration(t, true)
	defer g.release()
	table, agent := g.requireAgentAdmittedAndChildRefused()
	launcher, ok := table.Get(os.Getpid())
	if !ok {
		t.Fatalf("the launcher, pid %d, is not in the process table", os.Getpid())
	}
	if agent.PIDNamespace != launcher.PIDNamespace {
		t.Errorf("the agent is in %s, want the launcher's %s: a microVM role has no PID namespace of its own", agent.PIDNamespace, launcher.PIDNamespace)
	}
	if agent.Exe != g.exe {
		t.Errorf("the launcher read the agent's exe as %q, want %s", agent.Exe, g.exe)
	}
	if start, err := memoryguard.ReadStartTime("/proc", agent.PID); err != nil || start != agent.StartTime {
		t.Errorf("the launcher read the agent's start time as %d (%v), want the scan's %d", start, err, agent.StartTime)
	}
	if dumpableAsTheCheckReads(t, agent.PID) {
		t.Errorf("the agent, pid %d, of a microVM pod's generation is dumpable; want its preload's stand-in to have made it not dumpable", agent.PID)
	}
}

func TestASealedRolesExecutableKeepsTheWriterAndMemoryIdentity(t *testing.T) {
	t.Parallel()
	for _, microVM := range []bool{false, true} {
		t.Run(fmt.Sprintf("microVM=%t", microVM), func(t *testing.T) {
			if microVM && !inMicroVMStage(t) {
				return
			}
			g := startPeerGenerationUsing(t, microVM, true)
			defer g.release()
			table, agent := g.requireAgentAdmittedAndChildRefused()
			g.m.mu.Lock()
			active := g.m.child
			harness := active.harness
			g.m.mu.Unlock()
			if harness == nil || !harness.matches("/proc", agent.PID) {
				t.Fatal("the SQL writer is not executing the launcher's verified sealed executable")
			}
			init, _ := table.Get(active.pid)
			shim := roleShim(table, init, g.exe)
			found := preparedRoleAgent(table, shim, g.exe, "/proc", harness)
			if found == nil || found.PID != agent.PID {
				t.Fatalf("the memory classifier found %v, want admitted agent pid %d", found, agent.PID)
			}
			if !strings.HasPrefix(agent.Exe, harnessMemfdPrefix) {
				t.Fatalf("the writer executes %s, want a sealed executable", agent.Exe)
			}
		})
	}
}

func cachedClient(path string) func(context.Context, shimwire.HarnessIdentity, []string, io.Writer) (*os.File, os.FileInfo, error) {
	return func(_ context.Context, h shimwire.HarnessIdentity, _ []string, _ io.Writer) (*os.File, os.FileInfo, error) {
		return sealHarness(path, h.SHA256)
	}
}

func TestPreparingTheReplacementLeavesTheOldProcessUntilVerifiedStart(t *testing.T) {
	t.Parallel()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(sleep)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cached := filepath.Join(dir, "cached")
	if err := os.WriteFile(cached, body, 0o700); err != nil {
		t.Fatal(err)
	}
	var storeDown atomic.Bool
	dialer := &sessionDialer{addr: idleUpstream(t), check: func() error {
		if storeDown.Load() {
			return errors.New("the session database refused the candidate")
		}
		return nil
	}}
	g := newSessionRig(t, Config{prepareClient: cachedClient(cached), SessionDatabase: testDatabase, SessionDialer: dialer.build})
	old := shimwire.LauncherStart{ID: "old", Generation: 1, Argv: []string{sleep, "600"}, Files: map[string]string{"old": "old generation file"}}
	if result := g.start(old); !result.OK || g.latest.Child == nil {
		t.Fatalf("earlier process did not start: %+v", result)
	}
	pid := g.latest.Child.PID
	assertOld := func() {
		t.Helper()
		if g.latest.Child == nil || g.latest.Child.PID != pid {
			t.Fatalf("launcher state = %+v, want old process %d", g.latest, pid)
		}
		if executable, err := os.Readlink(processExecutable("/proc", pid)); err != nil || filepath.Base(executable) != "sleep" {
			t.Fatalf("earlier process %d no longer runs sleep: %q, %v", pid, executable, err)
		}
		if file, err := os.ReadFile(filepath.Join(g.generationDir(1), "old")); err != nil || string(file) != "old generation file" {
			t.Fatalf("the earlier process's file changed: %q, %v", file, err)
		}
		conn, err := net.Dial("unix", filepath.Join(g.generationDir(1), ompsessions.SocketName))
		if err != nil {
			t.Fatalf("the earlier process's session proxy stopped: %v", err)
		}
		_ = conn.Close()
	}
	want := shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
	wrong := want
	wrong.SHA256 = strings.Repeat("a", 64)
	if got := g.answer(shimwire.LauncherPrepareHarness{ID: "wrong", Generation: 2, Harness: wrong, Env: wrong.Environment()}).(shimwire.LauncherPrepareHarnessResult); got.OK || !strings.Contains(got.Error, "does not match the selected SHA-256") {
		t.Fatalf("preparing wrong bytes answered %+v", got)
	}
	assertOld()
	candidate := shimwire.LauncherStart{ID: "missing-preparation", Generation: 2, Argv: []string{"/proc/self/fd/3", "600"},
		Env: want.Environment(), PreparedHarness: "wrong", Replace: &shimwire.LauncherStop{ID: "replace-1", Generation: 1, GraceMs: 1000}}
	if got := g.start(candidate); got.OK {
		t.Fatalf("unprepared replacement answered %+v", got)
	}
	assertOld()
	storeDown.Store(true)
	if got := g.answer(shimwire.LauncherPrepareHarness{ID: "store-down", Generation: 2, Harness: want, Env: want.Environment()}).(shimwire.LauncherPrepareHarnessResult); !got.OK {
		t.Fatalf("preparing the executable with the store down answered %+v", got)
	}
	candidate.ID, candidate.PreparedHarness = "refused-by-database", "store-down"
	if got := g.start(candidate); got.OK || got.PreservedGeneration != 1 {
		t.Fatalf("replacement refused by the session store answered %+v", got)
	}
	assertOld()
	if _, err := os.Lstat(g.generationDir(2)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("candidate left files or a session proxy behind: %v", err)
	}
	storeDown.Store(false)
	if got := g.answer(shimwire.LauncherPrepareHarness{ID: "right", Generation: 2, Harness: want, Env: want.Environment()}).(shimwire.LauncherPrepareHarnessResult); !got.OK || got.Harness != want {
		t.Fatalf("preparing the selected bytes answered %+v", got)
	}
	assertOld()
	if err := os.WriteFile(cached, []byte("wrong executable"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = g.conn.Close()
	g.accept()
	assertOld()
	candidate.ID, candidate.PreparedHarness = "replace", "right"
	if got := g.start(candidate); !got.OK || g.latest.Child.Generation != 2 {
		t.Fatalf("start with prepared bytes answered %+v, state %+v", got, g.latest)
	}
	conn, err := net.Dial("unix", filepath.Join(g.generationDir(2), ompsessions.SocketName))
	if err != nil {
		t.Fatalf("the replacement could not open its final session socket: %v", err)
	}
	_ = conn.Close()
	process := g.latest.Child.PID
	testwait.Eventually(t, "generation 2 to exec the prepared executable", func() bool {
		actual, err := os.ReadFile(processExecutable("/proc", process))
		return err == nil && sha256.Sum256(actual) == sha256.Sum256(body)
	})
}

//nolint:paralleltest // sessionDatabaseAt sets PGPASSWORD for this process.
func TestAStoppedHarnessIsRecoveredFromItsRunningExecutable(t *testing.T) {
	for _, fault := range []string{"startup", "socket", "credential", "installed", "wrong installed digest", "stale challenge", "newer journal"} {
		t.Run(fault, func(t *testing.T) { recoverStoppedHarness(t, fault) })
	}
}

func recoverStoppedHarness(t *testing.T, fault string) {
	t.Helper()
	stage := shortTempDir(t)
	t.Setenv("TMPDIR", stage)
	checkStaging := func() {
		t.Helper()
		entries, err := os.ReadDir(stage)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".g-") {
				t.Fatalf("abandoned private staging directory %s", entry.Name())
			}
		}
	}
	if err := helperCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache")
	dsn := testdb.PlainDatabase(t, "legion_harness_recovery")
	database, dialer := sessionDatabaseAt(t, dsn)
	file := filepath.Join(dir, "dsn")
	if err := os.WriteFile(file, []byte(dsn), 0o600); err != nil {
		t.Fatal(err)
	}
	g := claudeRigOn(t, newSessionRig(t, Config{prepareClient: cachedClient(cache), harnessDefaults: dir, StopGrace: time.Second,
		SessionDatabase: database, SessionDialer: dialer.build}), file)
	byID := fault == "newer journal"
	if byID {
		g.transcript = "/home/legion/.omp/profiles/legion/agent/sessions/--original--/2026-11-19T22-12-27-829Z_" + claudeSession + ".jsonl"
	}
	if _, err := ompsessions.Import(t.Context(), g.conn, g.transcript, []byte("{}\n"), time.Now()); err != nil {
		t.Fatal(err)
	}
	prepare := func(id, source, version string, generation uint64) shimwire.HarnessIdentity {
		t.Helper()
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cache, data, 0o700); err != nil {
			t.Fatal(err)
		}
		h := shimwire.HarnessIdentity{Tool: "omp", Version: version, SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
		if got := g.answer(shimwire.LauncherPrepareHarness{ID: id, Generation: generation, Harness: h, Env: h.Environment()}).(shimwire.LauncherPrepareHarnessResult); !got.OK {
			t.Fatalf("prepare: %+v", got)
		}
		return h
	}
	start := func(generation uint64, prepared string, h shimwire.HarnessIdentity) shimwire.LauncherStart {
		command := shimwire.LauncherStart{ID: fmt.Sprint(generation), Generation: generation, Argv: []string{exe, shimArgument},
			PreparedHarness: prepared, ResumeFile: g.transcript, Files: map[string]string{"boot": fmt.Sprint(generation)},
			Env: append(h.Environment(), peerPlanEnv+`={"Sleep":true}`, ompsessions.StorageVariable+"="+ompsessions.SQLStorage,
				ompsessions.DSNFileVariable+"="+filepath.Join(g.generationDir(generation), ompsessions.DSNFileName))}
		if byID {
			command.ResumeFile, command.ResumeSession = "", claudeSession
			command.Argv = append(command.Argv, "--resume="+claudeSession)
		}
		return command
	}
	installed := fault == "installed" || fault == "wrong installed digest"
	var prior shimwire.HarnessIdentity
	var first shimwire.LauncherStart
	if installed {
		data, err := os.ReadFile(sleep)
		if err != nil {
			t.Fatal(err)
		}
		prior = shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
		expected := prior.SHA256
		if fault == "wrong installed digest" {
			expected = strings.Repeat("b", 64)
		}
		if err := os.WriteFile(filepath.Join(dir, "omp"), []byte(prior.Version+" "+expected+"\n"), 0o444); err != nil {
			t.Fatal(err)
		}
		first = start(1, "", prior)
		first.AgentExecutable = sleep
		first.Env = withoutHarnessSelection(first.Env)
	} else {
		prior = prepare("first", sleep, "1.2.3", 1)
		first = start(1, "first", prior)
	}
	if got := g.start(first); !got.OK {
		t.Fatalf("initial start: %+v", got)
	}
	running := func() bool {
		if g.latest.Child == nil {
			return false
		}
		table, err := memoryguard.Scan("/proc")
		if err != nil {
			return false
		}
		for _, agent := range table.Children(g.latest.Child.PID) {
			if installed && g.latest.Child.Generation == 1 && agent.Exe == sleep {
				return true
			}
			if agent.Exe == harnessMemfdPrefix+prior.SHA256+harnessMemfdSuffix {
				return true
			}
		}
		return false
	}
	testwait.Eventually(t, "serving executable to start", running)
	failed := prepare("next", "/usr/bin/false", "1.2.4", 2)
	candidate := start(2, "next", failed)
	candidate.Replace = &shimwire.LauncherStop{ID: "retire", Generation: 1, GraceMs: 1000}
	var reason string
	switch fault {
	case "socket":
		candidate.Files[ompsessions.SocketName] = "occupied"
		reason = "sessionproxy: activate"
	case "credential":
		writeHosts(t, g.generationDir(1), "ghs_fixture", "implement")
		candidate.GitHubCredential = credentialFor("ghs_fixture", 3*time.Second)
		candidate.Env = append(candidate.Env, "LEGION_GH_OWNERS_DIR="+g.generationDir(1))
		reason = "credential changed"
	case "startup", "installed", "wrong installed digest", "newer journal", "stale challenge":
		candidate.AgentExecutable = shimwire.DefaultOMPExecutable
		reason = "role exited"
	}
	candidate.AwaitCredential = byID || fault == "stale challenge"
	got := g.start(candidate)
	if candidate.AwaitCredential {
		if got.OK || got.ID != candidate.ID || got.Challenge == "" || got.StoppedGeneration != 1 {
			t.Fatalf("not a stopped-generation challenge: %+v", got)
		}
		response := shimwire.LauncherCredentialReady{ID: candidate.ID, Challenge: got.Challenge, Ready: true}
		if fault == "stale challenge" {
			response.Challenge += "-other"
			reason = "did not publish"
		}
		got = g.answer(response).(shimwire.LauncherStartResult)
	}
	checkStaging()
	if fault == "wrong installed digest" {
		if got.OK || got.PreservedGeneration != 1 || got.Recovery != nil || !running() {
			t.Fatalf("unverified installed executable did not preserve the running generation: %+v", got)
		}
		if data, err := os.ReadFile(filepath.Join(g.generationDir(1), "boot")); err != nil || string(data) != "1" {
			t.Fatalf("lost the serving credential: %v", err)
		}
		return
	}
	if got.OK || !strings.Contains(got.Error, reason) || got.Recovery == nil || got.Recovery.StoppedGeneration != 1 || got.Recovery.Harness != prior {
		t.Fatalf("late startup failure: %+v", got)
	}
	for _, generation := range []uint64{1, 2} {
		if _, err := os.Lstat(g.generationDir(generation)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("generation %d left a credential or session socket: %v", generation, err)
		}
	}
	if err := os.Remove(cache); err != nil {
		t.Fatal(err)
	}
	_ = g.rig.conn.Close()
	g.accept()
	if replay := g.start(candidate); replay.Recovery == nil || *replay.Recovery != *got.Recovery {
		t.Fatalf("replay after reconnect: %+v", replay)
	}
	if byID {
		newer := strings.Replace(g.transcript, "--original--", "--newer--", 1)
		if _, err := ompsessions.Import(t.Context(), g.conn, newer, []byte("{}\n"), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if found, ok, err := ompsessions.FindByID(t.Context(), g.conn, claudeSession); err != nil || !ok || found != newer {
			t.Fatalf("an ordinary lookup should return %q, got %q (%v)", newer, found, err)
		}
	}
	wrong := start(3, got.Recovery.ID, prior)
	wrong.ID, wrong.ResumeFile = "wrong-session", g.transcript+".other"
	wrong.ResumeSession = ""
	if refused := g.start(wrong); refused.OK || !strings.Contains(refused.Error, "prepared session") {
		t.Fatalf("recovery bound to a different transcript: %+v", refused)
	}
	if result := g.start(start(3, got.Recovery.ID, prior)); !result.OK {
		t.Fatalf("recovery: %+v", result)
	}
	testwait.Eventually(t, "held executable to resume offline", running)
	if byID {
		argv, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", g.latest.Child.PID))
		if err != nil || !slices.Contains(strings.Split(string(argv), "\x00"), "--resume="+g.transcript) {
			t.Fatalf("recovery did not resume the exact original file: %q (%v)", argv, err)
		}
	}
	if _, err := os.Stat(filepath.Join(g.generationDir(3), ompsessions.SocketName)); err != nil {
		t.Fatalf("the recovered role has no session socket: %v", err)
	}
	if got, ok := g.row(g.transcript); !ok || got != "{}\n" {
		t.Fatalf("the serving transcript changed during recovery: %q, present=%v", got, ok)
	}
	if data, err := os.ReadFile(filepath.Join(g.generationDir(3), "boot")); err != nil || string(data) != "3" {
		t.Fatalf("recovery credential: %q, %v", data, err)
	}
	g.stop(3)
	checkStaging()
	if _, err := os.Lstat(g.generationDir(3)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the successfully recovered generation left private files after exit: %v", err)
	}
	if result := g.start(start(4, got.Recovery.ID, prior)); result.OK {
		t.Fatal("the recovery was usable twice")
	}
}

func TestACommittedPreparedStartFinishesAfterADaemonReconnect(t *testing.T) {
	t.Parallel()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(sleep)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cached := filepath.Join(dir, "cached")
	if err := os.WriteFile(cached, body, 0o700); err != nil {
		t.Fatal(err)
	}
	token := ownToken("launcher-token")
	endpoint := listenForLauncher(t, token)
	managers, err := newManagers(Config{Connect: "tcp://" + endpoint.Addr().String(), Token: token,
		Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", PrivateDir: shortTempDir(t),
		Stderr: &lockedBuffer{}, StopGrace: time.Second, prepareClient: cachedClient(cached)}, &pidGuard{})
	if err != nil {
		t.Fatal(err)
	}
	m := managers[0]
	t.Cleanup(m.stopActive)
	marks := make(chan startMark, 2)
	m.childStarting = func(mark startMark) { marks <- mark }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	served := make(chan error, 2)
	accept := func() *roleConn {
		go func() { _, err := m.serve(ctx, endpoint.Addr().String()); served <- err }()
		g := acceptRole(t, endpoint)
		g.acknowledge()
		return g
	}
	g := accept()
	began, stopping, release := filepath.Join(dir, "began"), filepath.Join(dir, "stopping"), filepath.Join(dir, "release")
	old := shimwire.LauncherStart{ID: "old", Generation: 1, Argv: []string{"/bin/sh", "-c",
		`trap 'touch "$1"; while [ ! -f "$2" ]; do sleep 0.01; done; exit 0' TERM; touch "$3"; while :; do sleep 0.01; done`,
		"wait-at-stop", stopping, release, began}}
	if got := g.start(old); !got.OK {
		t.Fatalf("start old generation: %+v", got)
	}
	testwait.Receive(t, "the old launch's start mark", marks)
	testwait.Eventually(t, "the old generation to install its TERM handler", func() bool {
		_, err := os.Stat(began)
		return err == nil
	})
	want := shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
	if got := g.answer(shimwire.LauncherPrepareHarness{ID: "selected", Generation: 2, Harness: want, Env: want.Environment()}).(shimwire.LauncherPrepareHarnessResult); !got.OK {
		t.Fatalf("prepare: %+v", got)
	}
	credential := credentialFor("ghs_fixture", 3*time.Second)
	candidate := shimwire.LauncherStart{ID: "candidate", Generation: 2, Argv: []string{"/proc/self/fd/3", "600"},
		Env:              append(want.Environment(), "LEGION_GH_OWNERS_DIR="+credentialFiles(t, "ghs_fixture", "implement")),
		GitHubCredential: credential,
		PreparedHarness:  "selected", Replace: &shimwire.LauncherStop{ID: "stop-old", Generation: 1, GraceMs: 10000}}
	g.send(candidate)
	testwait.Eventually(t, "the selected start to cross the old-stop commit", func() bool {
		_, err := os.Stat(stopping)
		return err == nil
	})
	_ = g.conn.Close()
	mark := testwait.Receive(t, "the candidate's start mark", marks)
	testwait.Returns(t, "the launcher to read the disconnected daemon's EOF", func() { <-mark.connectionEnded })
	testwait.Eventually(t, "the already-satisfied credential wait deadline to pass during drain", func() bool {
		return time.Since(mark.received) >= time.Duration(credential.WaitMs)*time.Millisecond
	})
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the first launcher connection to return", served)
	g = accept()
	if got := g.start(candidate); !got.OK || g.latest.Child == nil || g.latest.Child.Generation != 2 {
		t.Fatalf("replayed prepared start after the stop commit: %+v, state %+v", got, g.latest)
	}
}

func TestAMicroVMGenerationsAgentIsPreloadedNotDumpable(t *testing.T) {
	// Not parallel: it sets the environment variable BUN_OPTIONS of the whole process (t.Setenv),
	for _, tc := range []struct {
		name    string
		microVM bool
	}{
		{"gVisor", false},
		{"microVM", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.microVM && !inMicroVMStage(t) {
				return
			}
			t.Setenv(shimwire.BunOptionsVariable, "--smol")
			g := startPeerGeneration(t, tc.microVM,
				shimwire.AgentPreloadVariable+"=/elsewhere/preload.ts", shimwire.NotDumpableParentVariable+"=1")
			defer g.release()
			_, agent := g.requireAgentAdmittedAndChildRefused()
			env := map[string]string{}
			for _, entry := range strings.Split(g.said(peerAgentEnviron), "\x00") {
				if name, value, ok := strings.Cut(entry, "="); ok {
					env[name] = value
				}
			}
			told := func(name string) string {
				if value, ok := env[name]; ok {
					return value
				}
				return "unset"
			}
			want := map[string]string{
				shimwire.BunOptionsVariable: "--smol", shimwire.AgentPreloadVariable: "unset", shimwire.NotDumpableParentVariable: "unset",
			}
			if tc.microVM {
				want = map[string]string{
					shimwire.BunOptionsVariable:        "--smol --preload=" + AgentPreloadModule,
					shimwire.AgentPreloadVariable:      AgentPreloadModule,
					shimwire.NotDumpableParentVariable: strconv.Itoa(agent.PPID),
				}
			}
			for name, value := range want {
				if got := told(name); got != value {
					t.Errorf("the agent was started with %s=%q, want %q", name, got, value)
				}
			}
			if dumpable := dumpableAsTheCheckReads(t, agent.PID); dumpable == tc.microVM {
				t.Errorf("the agent, pid %d, is dumpable: %v; want %v", agent.PID, dumpable, !tc.microVM)
			}
		})
	}
}
