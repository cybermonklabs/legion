//go:build linux

package launcher

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testskip"

	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"golang.org/x/sys/unix"
)

// shortScratchCaseEnv marks the test binary re-entered as the stage of a gVisor peer case
// (runInShortScratch). Its value is the name of the case the stage runs, so a helper the case
// re-enters in its turn, which inherits it under another name, is no stage.
const shortScratchCaseEnv = "LEGION_LAUNCHER_TEST_SHORT_SCRATCH_CASE"

// The stand-ins of the session peer test call prctl, which only Linux has, so this file sets the
// preload's stand-in they run (actAsPreload, sessionpeer_test.go), and the stage a gVisor peer
// case runs in where its sockets need one (inShortScratch), which mounts a memory filesystem.
func init() {
	helperChildVariables = append(helperChildVariables, shortScratchCaseEnv)
	actAsPreload = preloadStandIn
	inShortScratch = runInShortScratch
}

// runInShortScratch is inShortScratch under Linux. Where namespaceScratch gives the generation's
// sockets a directory outside /tmp that fits them, it answers true. Otherwise it runs t again in
// a user and mount namespace of its own (asShortScratchStage, runCaseInStage), where the stage's
// own scratch (stageScratch) holds them, and answers false; in that stage it makes its mounts its
// own and answers true.
func runInShortScratch(t *testing.T) bool {
	t.Helper()
	if os.Getenv(shortScratchCaseEnv) == t.Name() {
		if err := privateMounts(); err != nil {
			t.Fatal(err)
		}
		return true
	}
	requireRoleNamespaces(t)
	fits := true
	for _, socket := range []string{peerFixedSocket, writerSocket} {
		if _, _, ok := scratchOutsideTmp(t, socket); !ok {
			fits = false
		}
	}
	if fits {
		return true
	}
	runCaseInStage(t, shortScratchCaseEnv, "a user and mount namespace of its own", asShortScratchStage)
	return false
}

// asShortScratchStage starts stage in a user and mount namespace of its own, with uid and gid 0
// there mapped to the test's own, so that it may mount the memory filesystem of its scratch. It
// keeps the test's PID namespace and /proc, which a gVisor pod's launcher shares with its
// generations' role-inits, each of which makes a PID namespace of its own.
func asShortScratchStage(stage *exec.Cmd) {
	attr := roleStageAttr()
	attr.Cloneflags &^= syscall.CLONE_NEWPID
	stage.SysProcAttr = attr
	stage.WaitDelay = time.Second
}

// preloadStandIn is actAsPreload under Linux: pi-legion's preload module as the session peer
// test's agent stand-in and its child run it. Where BUN_OPTIONS names the module this launcher
// names (`--preload=<AgentPreloadModule>`) and shimwire.NotDumpableParentVariable names this
// process's parent, which only the agent's is, it makes this process not dumpable, as the module
// does. The stand-in alone, which the module does not, then lets any process trace it as far as
// Yama goes (traceableByAny), so that the runner's Yama decides nothing, as in a microVM guest,
// which has none. It leaves both variables as they are, so the agent's child carries them, as a
// Bun child that Oh My Pi starts with no environment of its own gets Bun's startup copy of them,
// and that child, whose parent is the agent, stays dumpable.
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

// makeNotDumpable makes this process not dumpable, as pi-legion's preload makes the agent
// (prctl(PR_SET_DUMPABLE, 0)), and reads PR_GET_DUMPABLE back.
func makeNotDumpable() error {
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("prctl(PR_SET_DUMPABLE, 0): %w", err)
	}
	if dumpable, err := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0); err != nil || dumpable != 0 {
		return fmt.Errorf("prctl(PR_GET_DUMPABLE) read %d (%v) after prctl(PR_SET_DUMPABLE, 0)", dumpable, err)
	}
	return nil
}

// traceableByAny lets any process trace this one as far as Yama decides
// (prctl(PR_SET_PTRACER, PR_SET_PTRACER_ANY)): where Yama is on, as on the CI runner (ptrace_scope
// 1), it refuses a process's ptrace attach access to a process that is not its descendant, and a
// microVM guest has no Yama, so a case that stands in for a guest's agent leaves the verdict to
// the other checks. A kernel without Yama answers the prctl EINVAL, since no module takes it, and
// there Yama decides nothing already: that EINVAL, where /proc/sys/kernel/yama is absent, is no
// failure, and every other error is.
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

// In a microVM role, an agent that is not dumpable refuses a command it runs, which runs
// as the role's uid 1000 in the agent's own user namespace with no capability there, each way such
// a command could act as the agent: a PTRACE_SEIZE of it, an open of its /proc/<pid>/mem, and a
// pidfd_getfd of one of its descriptors, its standard output. The control, in the same run: role
// B's agent, which stays dumpable, lets its own command do each of the three. Both agents let any
// process trace them as far as Yama goes (PR_SET_PTRACER_ANY), as a microVM guest has no Yama, so
// the runner's Yama decides none of what either command reads, and a refusal of role A's is the
// agent's dumpability's. Each runs in a stage of its own PID namespace, under the real role-init in
// microVM mode, which starts the agent in the nested user namespace a role's shim runs in
// (runRoleShim).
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

// dumpable is the stage of TestAMicroVMRolesNonDumpableAgentRefusesItsOwnCommands: one generation of
// role a, whose agent makes itself not dumpable, and then one of role b, whose agent stays
// dumpable, each agent's command acting as it, and each role's status.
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

// standAsAgentOfItsCommand is the agent of the dumpable case: it makes itself not dumpable where
// its plan says so (makeNotDumpable), lets any process trace it as far as Yama goes either way
// (traceableByAny), says what PR_GET_DUMPABLE then reads, and runs the probe as a command of its
// own, in its own user namespace, which tries to act as it (actAs).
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

// actAs prints, under label, this process's uid and what it reads where it tries to act as the
// process pid, as a command that would take the agent's admitted connection to the session database
// would: a PTRACE_SEIZE of it (seized), an open of its /proc/<pid>/mem (opened), and a
// pidfd_getfd of its descriptor 1 (tookDescriptor).
func actAs(label string, pid int) {
	fmt.Printf("%s uid=%d\n", label, os.Getuid())
	fmt.Printf("%s seize=%s\n", label, seized(pid))
	fmt.Printf("%s mem=%s\n", label, opened(filepath.Join("/proc", strconv.Itoa(pid), "mem")))
	fmt.Printf("%s getfd=%s\n", label, tookDescriptor(pid, 1))
}

// tookDescriptor is what a pidfd_getfd of the process pid's descriptor fd answers: `taken`, once
// the copy it made is closed again, or the name of the errno it was refused with, that of the
// pidfd_open before it where that is refused.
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

// A microVM pod's check refuses a connection from an agent that is still dumpable, with an
// error that names what it read: the agent's status and its /proc directory, each with the uid it
// is owned by, which are one uid where the agent is dumpable. A gVisor pod's check, whose guard is
// Yama's (requireTraceScope), admits that same agent as it always has. Once the agent's status is
// owned by another uid, as a process that is not dumpable has its status owned by root, the same
// microVM check admits it: it reads both owners again at each connection.
func TestAMicroVMSessionPeerRefusesADumpableAgentNamingWhatItRead(t *testing.T) {
	// Not parallel: it writes the package variable peerProc (newPeerRig), which the session
	// peer check reads; outside the tests that set it, only a launcher with a writer audience
	// runs that check, and every test that gives a launcher one is serial.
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
	// The control: a file of another owner stands for the status of an agent that is not dumpable,
	// which root owns: the root directory, or, for a test run by the root directory's own owner,
	// which may give a file of its own away, such a file given to uid 65534.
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
			testskip.SkipOutsideCI(t, "the test runs as uid %d, which owns /, and cannot give a file away to uid 65534: %v", owner, err)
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

// A real microVM role's agent is admitted, and its child is refused and logged, as a gVisor
// role's are (TestARealRolesAgentIsAdmittedAndItsChildIsRefused). The role-init runs with no PID
// namespace of its own, in the PID namespace of the test, which stands in for the launcher and
// runs in a stage of its own (inMicroVMStage): the peer check finds the agent by its place under
// the role-init and the shim in the launcher's process table (sessionPeer.findAgent), which no PID
// namespace of the role's decides, and the role-init's subreaper keeps every orphan of the role
// under it rather than under the launcher. The agent stand-in made itself not dumpable, as
// pi-legion's preload makes the agent (actAsPreload), and, which the stand-in alone does and the
// preload does not, let any process trace it as far as Yama goes (PR_SET_PTRACER_ANY), so the
// runner's Yama decides nothing; the launcher, which owns the role's user namespaces, still reads
// every file the check reads of it, its stat, exe, ns/pid and status, and admits its connection.
func TestARealMicroVMRolesAgentIsAdmittedAndItsChildIsRefused(t *testing.T) {
	// Not parallel: it writes the package variable roleHome (useRoleLayout, through
	// startPeerGeneration), which parallel tests read (roleCoverFlags); its other writes,
	// launcherExecutable and ptraceScopeFile, only a start under a writer audience reads.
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

// A microVM pod's launcher names pi-legion's preload module to the generation, over a
// module the daemon's start command carried, and the shim (its stand-in, which adds it as the shim
// does, shimwire.PreloadedAgentEnv) starts the agent with `--preload=<module>` after the
// BUN_OPTIONS the pod's environment sets and with its own pid as the parent, over a parent the
// start command carried; the agent is then not dumpable, as the launcher reads it. A gVisor pod's
// launcher names no module and takes out the one and the parent the start command carried, so
// the agent gets the pod's BUN_OPTIONS as they are and stays dumpable.
func TestAMicroVMGenerationsAgentIsPreloadedNotDumpable(t *testing.T) {
	// Not parallel: it writes the package variable roleHome (useRoleLayout, through
	// startPeerGeneration), which parallel tests read (roleCoverFlags), and the process's
	// environment (t.Setenv).
	for _, tc := range []struct {
		name    string
		microVM bool
	}{
		{"gVisor", false},
		{"microVM", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.microVM && !inMicroVMStage(t) || !tc.microVM && !inShortScratch(t) {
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
