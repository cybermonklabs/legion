//go:build linux

package launcher

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"golang.org/x/sys/unix"
)

// The stand-ins of the session peer test call prctl, which only Linux has, so this file sets the
// preload's stand-in they run (actAsPreload, sessionpeer_test.go).
func init() {
	actAsPreload = preloadStandIn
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

// v5 (1): in a microVM role, an agent that is not dumpable refuses a command it runs, which runs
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
