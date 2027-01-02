//go:build linux

package launcher

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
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

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	if err := check.admit(sessionproxy.Peer{PID: guardSelf}); err != nil {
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

func TestARealMicroVMRunOverACPIsAdmittedAndItsChildIsRefused(t *testing.T) {
	if !inMicroVMStage(t) {
		return
	}
	g := startPeerGenerationBy(t, true, true)
	defer g.release()
	_, agent := g.requireAgentAdmittedAndChildRefused()
	if dumpableAsTheCheckReads(t, agent.PID) {
		t.Errorf("the agent, pid %d, of a microVM pod's run over ACP is dumpable; want its preload's stand-in to have made it not dumpable", agent.PID)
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
	serving := &child{generation: old.Generation}
	m := &manager{scope: old.Generation, child: serving, requests: map[string]request{}}
	if err := candidate.Validate(); err != nil {
		t.Fatal(err)
	}
	refusal := m.startPrepared(t.Context(), candidate, startMark{}, nil)
	if refusal.OK || refusal.PreservedGeneration != old.Generation || m.scope != old.Generation || m.child != serving {
		t.Fatalf("missing preparation changed the serving generation, result %+v, scope %d", refusal, m.scope)
	}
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
const selectedAdapterHelper = "LEGION_TEST_SELECTED_ADAPTER"

func init() {
	if len(os.Args) < 2 || os.Args[1] != "test-adapter" && os.Args[1] != "claude" {
		return
	}
	mainHelpers[selectedAdapterHelper] = func() {
		if len(os.Args) == 2 && os.Args[1] == "test-adapter" {
			// Deliberately start a separate process with no inherited extra files.
			client := exec.Command(os.Getenv("CLAUDE_CODE_EXECUTABLE"), "claude", "--", agentProgramArgument)
			client.Stdin, client.Stdout, client.Stderr = os.Stdin, os.Stdout, os.Stderr
			if err := client.Run(); err != nil {
				os.Exit(1)
			}
			return
		}
		if err := RunClient(context.Background(), os.Args[1:], os.Stdout, os.Stderr); err != nil {
			os.Exit(1)
		}
	}
}

func TestOrdinaryStartOwnsOnlyItsAcceptedScope(t *testing.T) {
	t.Parallel()
	active := &child{generation: 1}
	m := &manager{scope: 1, child: active, namespaced: true, cfg: Config{MicroVM: true}, guard: &pidGuard{},
		private: filepath.Join(t.TempDir(), "missing"), requests: map[string]request{}}
	ordinary := func(generation uint64) shimwire.LauncherStart {
		return shimwire.LauncherStart{ID: randomID(), Generation: generation, Argv: []string{trueCommand}}
	}
	if got := m.start(t.Context(), ordinary(9), startMark{}); got.OK || m.scope != 1 || m.commandsEnded[1] || m.child != active {
		t.Fatal("a busy start claimed the live generation's scope")
	}
	m.child, m.lastStop = nil, 2
	if got := m.start(t.Context(), ordinary(2), startMark{}); got.OK || m.scope != 1 || m.commandsEnded[1] {
		t.Fatal("a stale start took a scope")
	}
	refused := ordinary(8)
	refused.Env = (shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: strings.Repeat("a", 64)}).Environment()
	if err := refused.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := m.start(t.Context(), refused, startMark{}); got.OK || m.scope != 1 || m.commandsEnded[1] {
		t.Fatal("an unprepared selection took a scope")
	}
	if got := m.start(t.Context(), ordinary(3), startMark{}); got.OK || m.scope != 3 || !m.commandsEnded[3] {
		t.Fatal("failed file preparation did not end the acquired scope")
	}

	g := newRig(t)
	marker := filepath.Join(t.TempDir(), "marker")
	if got := g.start(g.childStart(5, marker, map[string]string{"ENVOY_TOKEN": "envoy-5"})); !got.OK || got.RunningGeneration != 5 {
		t.Fatalf("start of generation 5 after the stop of generation 4 = %#v, want it running", got)
	}
	published(t, marker)
	busy := g.childStart(10, marker, nil)
	if got := g.start(busy); got.OK {
		t.Fatal("busy ordinary start succeeded")
	}
	g.stop(5)
	stale := g.childStart(5, marker, nil)
	stale.ID = randomID()
	if got := g.start(stale); got.OK {
		t.Fatal("stale ordinary start succeeded")
	}
	bad := g.childStart(6, marker, map[string]string{strings.Repeat("x", 300): "invalid"})
	if got := g.start(bad); got.OK {
		t.Fatal("credential preparation unexpectedly succeeded")
	}
	marker = filepath.Join(t.TempDir(), "next")
	if got := g.start(g.childStart(7, marker, map[string]string{"ENVOY_TOKEN": "envoy-5"})); !got.OK || got.RunningGeneration != 7 {
		t.Fatalf("start of generation 5 after the stop of generation 4 = %#v, want it running", got)
	}
	published(t, marker)
	g.stop(7)
}

func TestSelectedAgentTakesDirectTurnsAcrossReplacementAndRecovery(t *testing.T) {
	t.Run("direct", func(t *testing.T) { selectedAgentTurns(t, false) })
	t.Run("role namespace", func(t *testing.T) {
		t.Setenv("LEGION_TEST_REQUIRE_ROLE_NAMESPACES", "1")
		t.Cleanup(func() {
			if t.Skipped() {
				t.Error("role namespace recovery is required")
			}
		})
		selectedAgentTurns(t, true)
	})
}

func selectedAgentTurns(t *testing.T, namespaced bool) {
	t.Helper()
	if err := helperCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self := ownExecutable(t)
	cache := filepath.Join(t.TempDir(), "client")
	withLauncher(t, func(cfg *Config) {
		cfg.prepareClient, cfg.agentClaudeWrapper = cachedClient(cache), self
	})
	var a *agentLive
	if namespaced {
		a = newNamespacedAgentLive(t)
		if !a.conn.hello.PreparedAgentClaude {
			t.Fatal("launcher did not advertise prepared Claude orders")
		}
	} else {
		a = newAgentLive(t)
	}
	var conversation string
	prepare := func(generation uint64, source, version string) (string, shimwire.HarnessIdentity) {
		t.Helper()
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		// Different test ELF files must produce different measured identities.
		data = append(data, version...)
		h := shimwire.HarnessIdentity{Tool: "claude", Version: version, SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
		if err := os.WriteFile(cache, data, 0o700); err != nil {
			t.Fatal(err)
		}
		id := randomID()
		answer := a.conn.answer(shimwire.LauncherPrepareHarness{ID: id, Generation: generation, Harness: h, Env: h.Environment()}).(shimwire.LauncherPrepareHarnessResult)
		if !answer.OK || answer.ID != id || answer.Harness != h {
			t.Fatal("could not hold the selected client")
		}
		if err := os.Remove(cache); err != nil {
			t.Fatal(err)
		}
		return id, h
	}
	order := func(generation, previous uint64, id string, h shimwire.HarnessIdentity) shimwire.LauncherStart {
		cmd := a.order("implementer", generation)
		cmd.ID, cmd.PreparedHarness = randomID(), id
		cmd.Agent.Conversation, cmd.Agent.Executable = conversation, shimwire.ClaudeRuntimeExecutable
		cmd.Argv = []string{self, "test-adapter"}
		cmd.Env = append(cmd.Env, selectedAdapterHelper+"=1")
		cmd.Env = append(cmd.Env, h.Environment()...)
		if previous != 0 {
			cmd.Replace = &shimwire.LauncherStop{ID: randomID(), Generation: previous, GraceMs: 1000}
			cmd.AwaitCredential = true
		}
		return cmd
	}
	// The interrupted turn may be reported while the old run drains, or
	// from its journal before a later start returns. Answer it in either case.
	var ends []shimwire.LauncherTurnEnded
	answer := func(frame shimwire.Frame) shimwire.LauncherStartResult {
		t.Helper()
		a.conn.send(frame)
		for {
			switch got := a.conn.reply().(type) {
			case shimwire.LauncherTurnEnded:
				ends = append(ends, got)
				a.conn.send(shimwire.LauncherTurnEndedAnswer{ID: got.ID})
			case shimwire.LauncherStartResult:
				return got
			default:
				t.Fatalf("unexpected frame during start %T", got)
			}
		}
	}
	start := func(cmd shimwire.LauncherStart) shimwire.LauncherStartResult {
		t.Helper()
		got := answer(cmd)
		if cmd.Replace != nil {
			state := a.conn.latest
			if got.Challenge == "" || got.StoppedGeneration != cmd.Replace.Generation || state.Child != nil ||
				state.LastExit == nil || state.LastExit.Generation != cmd.Replace.Generation {
				t.Fatal("missing stopped report before the replacement challenge")
			}
			got = answer(shimwire.LauncherCredentialReady{ID: got.ID, Challenge: got.Challenge, Ready: true})
		}
		return got
	}
	turn := func(generation uint64, h shimwire.HarnessIdentity, text string) os.FileInfo {
		t.Helper()
		child := a.conn.latest.Child
		if child == nil || child.Generation != generation || child.Agent == nil || child.Agent.Conversation != conversation {
			t.Fatal("the serving conversation changed")
		}
		table, err := memoryguard.Scan(peerProc)
		if err != nil {
			t.Fatal(err)
		}
		adapter := child.PID
		if namespaced {
			children := table.Children(adapter)
			if len(children) != 1 {
				t.Fatal("role did not have a single adapter")
			}
			adapter = children[0].PID
		}
		clients := table.Children(adapter)
		if len(clients) != 1 || clients[0].Exe != harnessMemfdPrefix+h.SHA256+harnessMemfdSuffix {
			t.Fatal("the adapter did not launch the selected executable")
		}
		file, err := os.Open(processExecutable(peerProc, clients[0].PID))
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || checkClientSeals(int(file.Fd())) != nil || verifyDigest(file, h.SHA256) != nil {
			t.Fatal("the running child did not match the sealed selection")
		}
		a.checkTurn(t, generation, conversation, text)
		return info
	}
	first, previous := prepare(1, self, "2.1.1")
	if got := start(order(1, 0, first, previous)); !got.OK {
		t.Fatalf("initial order failed: %s", got.Error)
	}
	conversation = a.conversation(t)
	original := turn(1, previous, "message before replacement")
	invalid, mismatch := prepare(2, self, "2.1.2")
	mismatch.SHA256 = strings.Repeat("0", 64)
	if got := a.conn.start(order(2, 1, invalid, mismatch)); got.OK || got.Challenge != "" || got.PreservedGeneration != 1 {
		t.Fatal("an inconsistent order retired the serving agent")
	}
	if !os.SameFile(original, turn(1, previous, "message after refusal")) {
		t.Fatal("refusal replaced the original executable")
	}
	second, selected := prepare(3, self, "2.1.3")
	if got := start(order(3, 1, second, selected)); !got.OK {
		t.Fatalf("replacement failed: %s", got.Error)
	}
	serving := turn(3, selected, "message after replacement")
	if os.SameFile(original, serving) {
		t.Fatal("the original executable remained in service")
	}
	bad, exits := prepare(4, trueCommand, "2.1.4")
	message, marker := randomID(), randomID()
	held := marker + " " + agentruntest.Hold
	request := func(generation uint64) string {
		t.Helper()
		accepted, ok := a.promptMessage(t, generation, conversation, message, held).(launcherwire.TurnStarted)
		if !ok || accepted.Turn == "" {
			t.Fatal("message was not accepted")
		}
		return accepted.Turn
	}
	shown := func() []string {
		t.Helper()
		rows := (&agentruntest.Agent{ConfigDir: a.configDir()}).Shown(conversation)
		if strings.Count(strings.Join(rows, "\n"), marker) != 1 {
			t.Fatal("expected exactly one copy of the accepted message in the conversation")
		}
		return rows
	}
	// Drop the socket as soon as the response starts. The caller never
	// decodes an acceptance and must retry with the original message ID.
	lost := a.askMessage(t, 3, conversation, message, held)
	if err := lost.SetReadDeadline(time.Now().Add(waitBound(t))); err != nil {
		t.Fatal(err)
	}
	var firstByte [1]byte
	if n, err := lost.Read(firstByte[:]); n != 1 || err != nil {
		t.Fatalf("missing response before disconnect: %d, %v", n, err)
	}
	if err := lost.Close(); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "first turn recorded before retry", func() bool {
		rows := (&agentruntest.Agent{ConfigDir: a.configDir()}).Shown(conversation)
		return strings.Contains(strings.Join(rows, "\n"), marker)
	})
	shown()
	accepted := request(3)
	if request(3) != accepted || len(ends) != 0 {
		t.Fatal("retry did not refer to the outstanding turn")
	}
	before := shown()
	failed := start(order(4, 3, bad, exits))
	if failed.OK || failed.Recovery == nil || failed.Recovery.StoppedGeneration != 3 || failed.Recovery.Harness != selected {
		t.Fatal("the early exit lost the serving client")
	}
	if !slices.Equal(before, shown()) {
		t.Fatal("failed startup rewrote the conversation")
	}
	if got := start(order(5, 0, failed.Recovery.ID, selected)); !got.OK {
		t.Fatalf("recovery failed: %s", got.Error)
	}
	for len(ends) < 2 {
		ends = append(ends, a.turnEnd(t))
	}
	if len(ends) != 2 || ends[0].Generation != 3 || ends[0].Session != conversation || ends[0].End.Turn != accepted ||
		ends[0].End.Reason != launcherwire.EndReasonInterrupted || ends[1].Generation != 5 || ends[1].Session != conversation ||
		ends[1].End.Reason != launcherwire.EndReasonCompleted || ends[1].End.Turn == "" || ends[1].End.Turn == accepted {
		t.Fatal("expected interruption and one completed continuation in the same conversation")
	}
	resumed := shown()
	if len(resumed) != len(before)+1 || !slices.Equal(resumed[:len(before)], before) || request(5) != accepted || !slices.Equal(shown(), resumed) {
		t.Fatal("recovery or duplicate delivery lost the original turn or repeated its prompt")
	}
	if !os.SameFile(serving, turn(5, selected, "message after recovery")) {
		t.Fatal("recovery did not use the held executable")
	}
	if rows := shown(); len(rows) != len(resumed)+1 || !slices.Equal(rows[:len(resumed)], resumed) {
		t.Fatal("subsequent turn did not extend the resumed conversation exactly once")
	}
	a.conn.stop(5)
}

func TestAnAdapterGetsOnlyTheSealedClaudeForItsGeneration(t *testing.T) {
	t.Parallel()
	data := []byte("the selected client")
	path := filepath.Join(t.TempDir(), "client")
	if err := os.WriteFile(path, data, 0o700); err != nil {
		t.Fatal(err)
	}
	h := shimwire.HarnessIdentity{Tool: "claude", Version: "2.1.1", SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	file, original, err := sealHarness(path, h.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(shortTempDir(t), agentClientSocket)
	closeClient, err := serveAgentClient(socket, file)
	if err != nil {
		t.Fatal(err)
	}
	defer closeClient()
	wrong := h
	wrong.SHA256 = strings.Repeat("0", 64)
	if f, err := receiveAgentClient(socket, wrong); err == nil {
		f.Close()
		t.Fatal("accepted the wrong digest")
	}
	for range 2 {
		client, err := receiveAgentClient(socket, h)
		if err != nil {
			t.Fatal(err)
		}
		got, err := client.Stat()
		client.Close()
		if err != nil || !os.SameFile(original, got) {
			t.Fatalf("the adapter received a different file, error %v", err)
		}
	}
	closeClient()
	if f, err := receiveAgentClient(socket, h); err == nil {
		f.Close()
		t.Fatal("a retired generation provided a client")
	}
}

type finishWithError struct{ net.Conn }

func (c finishWithError) Write(line []byte) (int, error) {
	n, err := c.Conn.Write(line)
	if err == nil && n == len(line) {
		return n, net.ErrClosed
	}
	return n, err
}

func TestPreservedHarnessRedialAndNextSwitch(t *testing.T) {
	recoverStoppedHarness(t, "preserved-redial")
}

func checkIncumbent(t *testing.T, g *claudeRig, first shimwire.LauncherStart) {
	t.Helper()
	project, _ := claim.ProjectToken("legion")
	token, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	loc := func(gen uint64) runtime.Locator {
		return runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation(g.hello.PodUID, gen),
			Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "test", PodUID: g.hello.PodUID, Generation: gen, Container: runtime.IssuePodContainer}}
	}
	owner := launcherconn.New(nil, nil, slog.New(slog.DiscardHandler))
	s := owner.Accept(token, "test", time.Time{}, g.hello)
	left, right := net.Pipe()
	defer right.Close()
	go s.ServeLauncher(left, bufio.NewReader(left), shimwire.NewWriter(left))
	report := shimwire.NewWriter(right)
	if err := report.WriteFrame(g.latest); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "incumbent state", s.FirstState())
	bound, err := s.PreparedHandoff(loc(first.Generation), first)
	if err != nil || !owner.WatchHarness(bound).Current() {
		t.Fatal("serving command lost its original evidence")
	}
	wrong := bound
	wrong.Command += "-wrong"
	if owner.HarnessOwner(wrong) != nil {
		t.Fatal("unrelated command inherited serving proof")
	}
}

func TestHeldClientBootAfterControllerLoss(t *testing.T) {
	for _, cut := range []string{"delivered", "write-error"} {
		t.Run(cut, func(t *testing.T) { recoverStoppedHarness(t, cut) })
	}
}

func resumeAfterControllerLoss(t *testing.T, g *claudeRig, previous, retry shimwire.LauncherStart, refusal shimwire.LauncherStartResult, cut string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	socket := filepath.Join(shortTempDir(t), "hello")
	boot := t.Name()
	payload, err := json.Marshal(peerPlan{Sleep: true, HelloSocket: socket, HelloBoot: boot})
	if err != nil {
		t.Fatal(err)
	}
	retry.Env = append(shimwire.WithoutEnv(retry.Env, peerPlanEnv), peerPlanEnv+"="+string(payload))
	conn := g.rig.conn
	if cut == "write-error" {
		conn = finishWithError{conn}
	}
	var delivery shimwire.Frame = retry
	if retry.Replace != nil {
		challenge := g.start(retry)
		if challenge.ID != retry.ID || challenge.StoppedGeneration != previous.Generation || challenge.Challenge == "" {
			t.Fatal("ordinary switch did not retire the incumbent")
		}
		delivery = shimwire.LauncherCredentialReady{ID: retry.ID, Challenge: challenge.Challenge, Ready: true}
	}
	complete, err := shimwire.NewWriter(conn).WriteFrameStatus(delivery)
	if !complete || (err != nil) != (cut == "write-error") {
		t.Fatal("did not reach the intended full-frame boundary")
	}
	_ = conn.Close()
	// No listener can have acknowledged the new client. A real redial must
	// report its child and the prior refusal before the readiness wait ends.
	observed := g.accept()
	if observed.Child == nil || observed.Child.Starting != retry.ID || observed.Child.Generation != retry.Generation || observed.LastStart == nil ||
		observed.LastStart.ID != previous.ID || (retry.Replace != nil) != observed.LastStart.OK ||
		retry.Replace == nil && (observed.LastStart.Recovery == nil || *observed.LastStart.Recovery != *refusal.Recovery) {
		t.Fatal("the launcher did not preserve the in-flight held child and refusal")
	}
	project, _ := claim.ProjectToken("legion")
	token, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	loc := func(gen uint64) runtime.Locator {
		return runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation(g.hello.PodUID, gen),
			Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "test", PodUID: g.hello.PodUID, Generation: gen, Container: runtime.IssuePodContainer}}
	}
	owner := launcherconn.New(nil, nil, slog.New(slog.DiscardHandler))
	s := owner.Accept(token, "test", time.Time{}, g.hello)
	left, right := net.Pipe()
	defer right.Close()
	go s.ServeLauncher(left, bufio.NewReader(left), shimwire.NewWriter(left))
	report := shimwire.NewWriter(right)
	if err := report.WriteFrame(observed); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "authenticated manager report", s.FirstState())
	h, err := s.PreparedHandoff(loc(retry.Generation), retry)
	if err != nil {
		t.Fatal(err)
	}
	old := loc(previous.Generation)
	if retry.Replace == nil {
		old = loc(refusal.Recovery.StoppedGeneration)
		h.RetryOf = &runtime.HarnessPredecessor{Command: previous.ID, Preparation: previous.PreparedHarness, Generation: previous.Generation, Receipt: *refusal.Recovery}
	}
	h.Previous, h.SessionFile = &old, retry.ResumeFile
	h.Commitment = supervise.HarnessCommitment(h, boot)
	row := supervise.Claim{Token: token, Generation: retry.Generation, Handoff: &h, SessionFile: retry.ResumeFile, State: supervise.StateLaunching}
	if owner.HarnessOwner(h) != nil || owner.WatchHarness(h).Current() || owner.ServingGeneration(h.Target) || row.MatchesHarness(boot+"-wrong") {
		t.Fatal("a pending start obtained serving access")
	}
	for _, change := range []func(*runtime.HarnessHandoff){
		func(v *runtime.HarnessHandoff) { v.Command += "-wrong" },
		func(v *runtime.HarnessHandoff) { v.Credential[0] ^= 1 },
		func(v *runtime.HarnessHandoff) {
			if v.RetryOf != nil {
				v.RetryOf.Receipt.ID += "-wrong"
			} else {
				v.Previous = nil
			}
		},
		func(v *runtime.HarnessHandoff) { v.SessionFile += "-wrong" },
	} {
		wrong, marker := row, h
		if h.RetryOf != nil {
			previous := *h.RetryOf
			marker.RetryOf = &previous
		}
		change(&marker)
		marker.Commitment = supervise.HarnessCommitment(marker, boot)
		wrong.Handoff = &marker
		if wrong.AwaitHarness(boot, owner) != nil {
			t.Fatal("an unrelated pending marker admitted the client")
		}
	}
	admitted := make(chan *runtime.HelloPermit, 1)
	await := func(raw string) *runtime.HelloPermit {
		p := row.AwaitHarness(raw, owner)
		if p != nil {
			select {
			case admitted <- p:
			default:
			}
		}
		return p
	}
	if row.AwaitHarness(boot+"-wrong", owner) != nil {
		t.Fatal("wrong boot proof admitted")
	}
	// Keep ordinary admission shut until the real final report and a queue
	// barrier establish that the provisional connection published no event.
	var confirmed atomic.Bool
	bind := func(_ context.Context, raw string, c claim.Token, gen uint64, disconnect func()) (func() bool, func(), *runtime.HelloPermit) {
		proof := owner.WatchHarness(h)
		if !confirmed.Load() || c != token || gen != retry.Generation || !row.MatchesHarness(raw) || proof.Terminal || !proof.Current() {
			return nil, nil, nil
		}
		permit := &runtime.HelloPermit{Claim: token, Generation: gen, Revoked: proof.Revoked, Admit: proof.Admit}
		stop := context.AfterFunc(proof.Revoked, disconnect)
		return permit.Current, func() { stop() }, permit
	}
	listener, err := stream.Listen(ctx, "unix://"+socket, func(raw string) (claim.Token, uint64, bool, bool, error) {
		if confirmed.Load() && row.MatchesHarness(raw) && owner.WatchHarness(h).Current() {
			return token, retry.Generation, false, true, nil
		}
		return "", 0, false, false, runtime.ErrHarnessUnconfirmed
	}, stream.Options{RPCTimeout: 10 * time.Second, AwaitHarness: await, BindHello: bind, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	p := testwait.Receive(t, "actual shim requested HelloAck", admitted)
	for {
		state, ok := g.next().(shimwire.LauncherState)
		if !ok || state.Child == nil || state.Child.PID != observed.Child.PID {
			t.Fatal("unexpected child replacement during readiness")
		}
		if err := report.WriteFrame(state); err != nil {
			t.Fatal(err)
		}
		if state.LastStart != nil && state.LastStart.ID == retry.ID {
			if !state.LastStart.OK || state.LastStart.RunningGeneration != retry.Generation {
				t.Fatal("the real client never became ready")
			}
			break
		}
	}
	testwait.Eventually(t, "real success replaces provisional observation", func() bool {
		valid := owner.HarnessOwner(h)
		return !p.Current() && valid != nil && valid()
	})
	if _, bound := listener.Conn(token); bound || row.AwaitHarness(boot, owner) != nil {
		t.Fatal("readiness acknowledgement became a serving session")
	}
	listener.Pass()
	mark, ok := testwait.Receive(t, "no provisional Hello", listener.Events()).(stream.Passed)
	if !ok {
		t.Fatal("provisional event escaped")
	}
	close(mark.Done)
	confirmed.Store(true)
	hello, ok := testwait.Receive(t, "ordinary client redial", listener.Events()).(stream.Hello)
	if !ok || hello.Claim != token || hello.Generation != retry.Generation || hello.Permit == nil || !hello.Permit.Current() {
		t.Fatal("the genuine client did not bind after the final result")
	}
	if _, bound := listener.Conn(token); !bound {
		t.Fatal("ordinary acknowledgement did not install the stream")
	}
	_ = right.Close()
	testwait.Eventually(t, "launcher loss revokes serving permission", func() bool {
		_, bound := listener.Conn(token)
		return !bound && !hello.Permit.Current()
	})
}

func TestAStoppedHarnessIsRecoveredFromItsRunningExecutable(t *testing.T) {
	for _, fault := range []string{"startup", "socket", "credential", "installed", "wrong installed digest", "stale challenge", "newer journal"} {
		t.Run(fault, func(t *testing.T) { recoverStoppedHarness(t, fault) })
	}
}

func recoverStoppedHarness(t *testing.T, fault string) {
	t.Helper()
	cut := fault
	if cut == "delivered" || cut == "write-error" {
		fault = "credential"
	}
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
	const journal = `{"type":"session","id":"` + claudeSession + `"}` + "\n"
	byID := fault == "newer journal"
	if byID {
		g.transcript = filepath.Join(dir, "--original--", "first_"+claudeSession+".jsonl")
	}
	if _, err := ompsessions.Import(t.Context(), g.conn, g.transcript, []byte(journal), time.Now()); err != nil {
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
	if cut == "preserved-redial" {
		checkIncumbent(t, g, first)
		pid := g.latest.Child.PID
		switchCommand := func(preparation string, harness shimwire.HarnessIdentity) shimwire.LauncherStart {
			cmd := start(2, preparation, harness)
			cmd.ID = "start-" + fmt.Sprint(cmd.Generation) + "-" + preparation
			cmd.AwaitCredential = true
			return cmd
		}
		refused := switchCommand("absent-preparation", prior)
		refused.Replace = &shimwire.LauncherStop{ID: "stop", Generation: first.Generation, GraceMs: 1000}
		for range 2 {
			if result := g.start(refused); result.OK || result.ID != refused.ID || result.PreservedGeneration != first.Generation {
				t.Fatal("pre-stop refusal was not replayed")
			}
		}
		_ = g.rig.conn.Close()
		state := g.accept()
		if state.Child == nil || state.Child.PID != pid || state.LastStart == nil || state.LastStart.ID != first.ID || !state.LastStart.OK {
			t.Fatal("redial lost the actual serving start")
		}
		checkIncumbent(t, g, first)
		next := prepare("next", sleep, "1.2.3", 2)
		switching := switchCommand("next", next)
		switching.Replace = refused.Replace
		if switching.Generation != refused.Generation || switching.Generation != 2 || switching.ID == refused.ID {
			t.Fatal("retry must reuse the refused generation under a fresh preparation")
		}
		resumeAfterControllerLoss(t, g, first, switching, shimwire.LauncherStartResult{}, cut)
		testwait.Eventually(t, "retained executable after ordinary switch", running)
		if got, ok := g.row(g.transcript); !ok || got != journal {
			t.Fatal("ordinary switch changed the conversation")
		}
		g.stop(switching.Generation)
		checkStaging()
		return
	}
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
			stale := response
			stale.Challenge += "-other"
			g.send(stale)
			response.Ready = false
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
		if _, err := ompsessions.Import(t.Context(), g.conn, newer, []byte(journal), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if found, ok, _, err := ompsessions.FindByID(t.Context(), g.conn, claudeSession); err != nil || !ok || found != newer {
			t.Fatalf("an ordinary lookup should return %q, got %q (%v)", newer, found, err)
		}
	}
	if cut == "delivered" || cut == "write-error" {
		resumeAfterControllerLoss(t, g, candidate, start(3, got.Recovery.ID, prior), got, cut)
	} else {
		wrong := start(3, got.Recovery.ID, prior)
		wrong.ID, wrong.ResumeFile = "wrong-session", g.transcript+".other"
		wrong.ResumeSession = ""
		if refused := g.start(wrong); refused.OK || !strings.Contains(refused.Error, "prepared session") {
			t.Fatalf("recovery bound to a different transcript: %+v", refused)
		}
		if result := g.start(start(3, got.Recovery.ID, prior)); !result.OK {
			t.Fatalf("recovery: %+v", result)
		}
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
	if got, ok := g.row(g.transcript); !ok || got != journal {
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

func TestPreparedLauncherUsesTheConfiguredDial(t *testing.T) {
	t.Parallel()
	m := &manager{role: "controller"}
	if !m.canPrepareHarnesses() {
		t.Fatal("the controller cannot prepare its selected client")
	}
	refused := errors.New("configured transport refused the peer")
	const address = "launcher-test"
	_, err := m.serve(t.Context(), address, func(_ context.Context, got string) (net.Conn, error) {
		if got != address {
			t.Fatalf("dialed %q, want %q", got, address)
		}
		return nil, refused
	})
	if !errors.Is(err, refused) {
		t.Fatalf("connection returned %v, want the configured transport's refusal", err)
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
		go func() { _, err := m.serve(ctx, endpoint.Addr().String(), testDialTCP); served <- err }()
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

func TestNamespacedLauncherAdvertisesOnlyFullGitHubFileVerification(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	token := ownToken("launcher-token")
	launcherDir := filepath.Join(root, "controller", RoleLauncherDir)
	if err := os.MkdirAll(launcherDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(launcherDir, LauncherTokenFile), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	endpoint := listenForLauncher(t, token)
	ms, err := newManagers(Config{Connect: "tcp://" + endpoint.Addr().String(), Sandbox: "legion-legion-controller", PodUID: "controller-pod",
		RolesDir: root, Roles: []string{"controller"}, Stdout: io.Discard, Stderr: io.Discard}, &pidGuard{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := ms[0].serve(ctx, endpoint.Addr().String(), testDialTCP); done <- err }()
	g := acceptRole(t, endpoint)
	data, err := json.Marshal(g.hello)
	var flags map[string]any
	if err != nil || json.Unmarshal(data, &flags) != nil {
		t.Fatal("could not read launcher capability flags")
	}
	old, _ := flags["gitHubHandoff"].(bool)
	full, _ := flags["gitHubFileHandoff"].(bool)
	t.Logf("namespaced role advertised default-token handoff=%t full-file handoff=%t", old, full)
	_ = g.conn.Close()
	testwait.Receive(t, "return from the hello socket", done)
	if old || !full {
		t.Fatal("the launcher did not advertise its own file-verification protocol exclusively")
	}
}

func TestFreshControllerSavesRetirementWhenTheGrantConnectionEnds(t *testing.T) {
	t.Parallel()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(sleep)
	if err != nil {
		t.Fatal(err)
	}
	token := ownToken("launcher-token")
	endpoint := listenForLauncher(t, token)
	managers, err := newManagers(Config{Connect: "tcp://" + endpoint.Addr().String(), Token: token,
		Sandbox: "legion-legion-controller", Role: "controller", PodUID: "controller-pod", PrivateDir: shortTempDir(t),
		Stderr: &lockedBuffer{}, StopGrace: time.Second, prepareClient: cachedClient(sleep)}, &pidGuard{})
	if err != nil {
		t.Fatal(err)
	}
	m := managers[0]
	t.Cleanup(m.stopActive)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	served := make(chan error, 2)
	accept := func() *roleConn {
		go func() { _, err := m.serve(ctx, endpoint.Addr().String(), testDialTCP); served <- err }()
		return acceptRole(t, endpoint)
	}
	g := accept()
	g.acknowledge()
	if result := g.start(shimwire.LauncherStart{ID: "old", Generation: 1, Argv: []string{sleep, "60"}}); !result.OK {
		t.Fatal("the controller's serving process did not start")
	}
	h := shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
	prepare := shimwire.LauncherPrepareHarness{ID: "prepared", Generation: 2, Harness: h, Env: h.Environment()}
	if got := g.answer(prepare).(shimwire.LauncherPrepareHarnessResult); !got.OK {
		t.Fatal("the controller fixture did not prepare")
	}
	g.send(shimwire.LauncherStart{ID: "fresh", Generation: 2, Argv: []string{sleep, "60"}, Env: h.Environment(), PreparedHarness: "prepared", AwaitCredential: true,
		Replace: &shimwire.LauncherStop{ID: "retire", Generation: 1, GraceMs: 1000}})
	if retired, ok := g.reply().(shimwire.LauncherStartResult); !ok || retired.Challenge == "" || retired.StoppedGeneration != 1 {
		t.Fatal("the serving process did not retire before the interrupted grant")
	}
	_ = g.conn.Close()
	testwait.Receive(t, "return from the interrupted grant socket", served)
	saved := accept().acknowledge()
	if saved.Child != nil || saved.LastExit == nil || saved.LastExit.Generation != 1 || saved.LastStart == nil ||
		saved.LastStart.ID != "fresh" || saved.LastStart.OK || saved.LastStart.Recovery != nil {
		t.Fatal("the same controller launcher did not retain the fresh refusal and old exit")
	}
	line, err := json.Marshal(saved.LastStart)
	var proof struct {
		RetiredGeneration uint64 `json:"retiredGeneration"`
	}
	if err != nil || json.Unmarshal(line, &proof) != nil || proof.RetiredGeneration != 1 {
		t.Fatal("the launcher saved the refusal without binding it to the generation it retired")
	}
}

func TestRoutingOnlyHandoffsRequireFullFileVerification(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"stale_full_inventory", "confirmed_full_inventory", "old_delayed_frame"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			sleep, err := exec.LookPath("sleep")
			if err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(sleep)
			if err != nil {
				t.Fatal(err)
			}
			const before, after = "example/old example/first\n", "example/old example/second\n"
			root := credentialFiles(t, "ghs_constant_fixture", "review")
			routing := filepath.Join(root, ghconfig.PairsFile)
			if err := os.WriteFile(routing, []byte(before), 0o600); err != nil {
				t.Fatal(err)
			}
			g := newSessionRig(t, Config{GHDir: root, prepareClient: cachedClient(sleep), StopGrace: time.Second})
			if got := g.start(shimwire.LauncherStart{ID: "old", Generation: 1, Argv: []string{sleep, "60"}}); !got.OK {
				t.Fatal("the serving process did not start")
			}
			h := shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
			if got := g.answer(shimwire.LauncherPrepareHarness{ID: "prepared", Generation: 2, Harness: h, Env: h.Environment()}).(shimwire.LauncherPrepareHarnessResult); !got.OK {
				t.Fatal("the fixed version did not prepare")
			}
			exe := testExecutable(t)
			plan, err := json.Marshal(peerPlan{Sleep: true, End: reentryEnd(t), Executable: exe})
			if err != nil {
				t.Fatal(err)
			}
			start := shimwire.LauncherStart{ID: "candidate", Generation: 2, Argv: []string{exe, shimArgument},
				Env: append(h.Environment(), peerPlanEnv+"="+string(plan)), PreparedHarness: "prepared", AwaitCredential: true,
				Replace: &shimwire.LauncherStop{ID: "retire", Generation: 1, GraceMs: 1000}}
			raw, err := json.Marshal(start)
			var wire map[string]any
			if err != nil || json.Unmarshal(raw, &wire) != nil {
				t.Fatal("encode the replacement")
			}
			hosts := "sjawhar/" + ghconfig.HostsFile
			credential := map[string]any{"hostsFile": hosts, "tokenDigest": shimwire.GitHubTokenDigest("ghs_constant_fixture"), "waitMs": 1200, "afterStop": true}
			if outcome != "old_delayed_frame" {
				credential["fileDigests"] = map[string]string{
					hosts:              shimwire.SequenceDigest([]byte(ghconfig.Hosts("ghs_constant_fixture"))),
					ghconfig.PairsFile: shimwire.SequenceDigest([]byte(after)),
				}
			}
			wire["gitHubCredential"] = credential
			raw, err = json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			if err := shimwire.NewWriter(g.conn).WriteLine(raw); err != nil {
				t.Fatal(err)
			}
			answer, ok := g.reply().(shimwire.LauncherStartResult)
			if !ok || answer.ID != start.ID {
				t.Fatal("the worker did not answer the replacement")
			}
			if outcome == "old_delayed_frame" {
				if answer.Challenge != "" || answer.OK || g.latest.Child == nil || g.latest.Child.Generation != 1 {
					t.Fatal("an older daemon's delayed frame displaced the serving role")
				}
				g.stop(1)
				return
			}
			if answer.StoppedGeneration != 1 || answer.Challenge == "" {
				t.Fatal("the launcher did not ask for the matching retirement grant")
			}
			if outcome == "confirmed_full_inventory" {
				if err := os.WriteFile(routing, []byte(after), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			g.send(shimwire.LauncherCredentialReady{ID: start.ID, Challenge: answer.Challenge, Ready: true})
			final := g.reply().(shimwire.LauncherStartResult)
			if outcome == "confirmed_full_inventory" {
				if !final.OK || g.latest.Child == nil || g.latest.Child.Generation != 2 {
					t.Fatal("the new routing file did not allow the replacement to start")
				}
				g.stop(2)
			} else if final.OK || g.latest.Child != nil {
				t.Fatal("the worker ran with stale routing even though its default token matched")
			}
		})
	}
}

func TestPreparedGitHubHandoffWaitsForRetirementAndChecksThePublishedDigest(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"matching", "wrong_digest", "stale_reply", "expired_reply", "stale_then_match", "missing_payload", "missing_routing", "partial_secondary", "stale_adopted", "matching_adopted"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			sleep, err := exec.LookPath("sleep")
			if err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(sleep)
			if err != nil {
				t.Fatal(err)
			}
			root := credentialFiles(t, "ghs_incumbent_fixture", "implement")
			wantGitHub := map[string]string{
				"sjawhar/hosts.yml": ghconfig.Hosts("ghs_candidate_fixture"),
				"acme/hosts.yml":    ghconfig.Hosts("ghs_new_secondary_fixture"),
				ghconfig.PairsFile:  "example/old example/replacement\n",
			}
			if outcome == "missing_payload" {
				if err := writeGitHubFiles(root, wantGitHub); err != nil {
					t.Fatal(err)
				}
			}
			partial := outcome == "missing_routing" || outcome == "partial_secondary" || outcome == "stale_adopted"
			if partial {
				if err := writeGitHubFiles(root, map[string]string{
					"sjawhar/hosts.yml": ghconfig.Hosts("ghs_candidate_fixture"),
					"acme/hosts.yml":    ghconfig.Hosts("ghs_old_secondary_fixture"),
					ghconfig.PairsFile:  "example/old example/new\n",
				}); err != nil {
					t.Fatal(err)
				}
			}
			g := newSessionRig(t, Config{GHDir: root, prepareClient: cachedClient(sleep), StopGrace: time.Second})
			if result := g.start(shimwire.LauncherStart{ID: "old", Generation: 1, Argv: []string{sleep, "60"}}); !result.OK {
				t.Fatal("the serving process did not start")
			}
			want := shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
			prepare := shimwire.LauncherPrepareHarness{ID: "selected", Generation: 2, Harness: want, Env: want.Environment()}
			if result := g.answer(prepare).(shimwire.LauncherPrepareHarnessResult); !result.OK {
				t.Fatal("the fixture executable did not prepare")
			}
			bound := 5 * time.Second
			if outcome == "stale_reply" || outcome == "expired_reply" || outcome == "stale_adopted" {
				bound = 700 * time.Millisecond
			}
			credential := credentialFor("ghs_candidate_fixture", bound)
			credential.AfterStop = true
			credential.DirectDelivery = outcome != "stale_adopted" && outcome != "matching_adopted"
			credential.FileDigests = shimwire.GitHubFileDigests(wantGitHub)
			exe := testExecutable(t)
			plan, err := json.Marshal(peerPlan{Sleep: true, End: reentryEnd(t), Executable: exe})
			if err != nil {
				t.Fatal(err)
			}
			candidate := shimwire.LauncherStart{ID: "candidate", Generation: 2, Argv: []string{exe, shimArgument},
				Env: append(want.Environment(), peerPlanEnv+"="+string(plan)), GitHubCredential: credential, PreparedHarness: "selected", AwaitCredential: true,
				Replace: &shimwire.LauncherStop{ID: "retire", Generation: 1, GraceMs: 1000}}
			g.send(candidate)
			challenge, ok := g.reply().(shimwire.LauncherStartResult)
			if !ok || challenge.Challenge == "" || challenge.StoppedGeneration != 1 || g.latest.Child != nil {
				t.Fatal("the launcher did not confirm retirement while the incumbent credential was still installed")
			}
			wantBefore := "ghs_incumbent_fixture"
			if partial || outcome == "missing_payload" {
				wantBefore = "ghs_candidate_fixture"
			}
			if token, err := ghconfig.DirToken(filepath.Join(root, "sjawhar")); err != nil || token != wantBefore {
				t.Fatal("the shared GitHub files changed before retirement")
			}
			reply := shimwire.LauncherCredentialReady{ID: candidate.ID, Challenge: challenge.Challenge, Ready: true,
				GitHub: &shimwire.LauncherGitHubFiles{Files: maps.Clone(wantGitHub)}}
			switch outcome {
			case "wrong_digest":
				reply.GitHub.Files[credential.HostsFile] = ghconfig.Hosts("ghs_wrong_fixture")
			case "stale_reply":
				reply.Challenge += "-stale"
			case "stale_then_match":
				g.send(shimwire.LauncherCredentialReady{ID: "prior-start", Challenge: challenge.Challenge, Ready: false})
				g.send(shimwire.LauncherCredentialReady{ID: candidate.ID, Challenge: "retired-challenge", Ready: false})
			case "missing_payload":
				reply.GitHub = nil
			case "missing_routing":
				delete(reply.GitHub.Files, ghconfig.PairsFile)
			case "partial_secondary":
				delete(reply.GitHub.Files, "acme/hosts.yml")
			case "stale_adopted":
				reply.GitHub = nil
			case "matching_adopted":
				if err := writeGitHubFiles(root, wantGitHub); err != nil {
					t.Fatal(err)
				}
				reply.GitHub = nil
			case "expired_reply":
			}
			if outcome != "expired_reply" {
				g.send(reply)
			}
			result, ok := g.reply().(shimwire.LauncherStartResult)
			if !ok || result.ID != candidate.ID {
				t.Fatal("the launcher did not complete the candidate's handoff")
			}
			if outcome == "matching" || outcome == "stale_then_match" || outcome == "matching_adopted" {
				if !result.OK || result.RunningGeneration != 2 || g.latest.Child == nil || g.latest.Child.Generation != 2 {
					t.Fatal("the matching GitHub files did not allow the candidate to execute")
				}
				for path, expected := range wantGitHub {
					body, err := os.ReadFile(filepath.Join(root, path))
					if err != nil || string(body) != expected {
						t.Fatal("the candidate started without its expected GitHub files")
					}
				}
				g.stop(2)
			} else if result.OK || g.latest.Child != nil {
				t.Fatal("a refused, stale or expired GitHub handoff let the candidate execute")
			}
			if partial {
				body, err := os.ReadFile(filepath.Join(root, ghconfig.PairsFile))
				if err != nil || string(body) != "example/old example/new\n" {
					t.Fatal("an incomplete handoff wrote to the incumbent's routing file")
				}
			}
		})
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
