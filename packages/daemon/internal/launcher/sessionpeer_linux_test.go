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

	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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

//nolint:paralleltest // it writes the package variable peerProc (newPeerRig), which the session peer check reads; outside the tests that set it, only a launcher with a writer audience runs that check, and every test that gives a launcher one is serial.
func TestAMicroVMSessionPeerRefusesADumpableAgentNamingWhatItRead(t *testing.T) {
	for _, tc := range []struct {
		name, role string
		rig        func(*testing.T) *peerRig
		check      func(*peerRig, *testing.T) *sessionPeer
	}{
		{"an Oh My Pi generation's agent", "agent", newPeerRig, (*peerRig).check},
		{"a Claude Code generation's bridge", "bridge", newClaudePeerRig, (*peerRig).checkClaude},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.rig(t)
			dir := filepath.Join(r.pod.proc, strconv.Itoa(peerAgent))
			status := filepath.Join(dir, "status")
			r.pod.writeWhole(status, "Name:\tagent\nState:\tS (sleeping)\nThreads:\t1\n")
			owner := os.Getuid()
			if err := tc.check(r, t).admit(sessionproxy.Peer{PID: peerAgent}); err != nil {
				t.Fatalf("a gVisor pod's check refused the dumpable %s: %v", tc.role, err)
			}
			r.manager.cfg.MicroVM = true
			check := tc.check(r, t)
			want := fmt.Sprintf("the %s of generation 4, pid %d, is still dumpable: %s is owned by uid %d and %s by uid %d,"+
				" where a process that is not dumpable has its status owned by root: a process of the role could then act as the %s"+
				" and use its connection to the session database", tc.role, peerAgent, status, owner, dir, owner, tc.role)
			if err := check.admit(sessionproxy.Peer{PID: peerAgent}); err == nil || err.Error() != want {
				t.Fatalf("a microVM pod's check answered the dumpable %s %v; want %q", tc.role, err, want)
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
				t.Fatalf("the %s whose status is owned by uid %d, not its own %d, was refused: %v", tc.role, other, owner, err)
			}
		})
	}
}

//nolint:paralleltest // it writes the package variable roleHome (useRoleLayout, through startPeerGeneration), which parallel tests read (roleCoverFlags); its other writes, launcherExecutable and ptraceScopeFile, only a start under a writer audience reads.
func TestARealMicroVMRolesAgentIsAdmittedAndItsChildIsRefused(t *testing.T) {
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

func TestAMicroVMGenerationsAgentIsPreloadedNotDumpable(t *testing.T) {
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
