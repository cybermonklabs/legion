package memoryguard

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

var harnessWire = &shimwire.LauncherMemoryGuard{ActPercent: 85, FloorPercent: 10, WaitSeconds: 5, IntervalMilliseconds: 100}

func classifyAgents(classes map[int]Class) Classifier {
	return func(t *Table) map[int]Class {
		out := map[int]Class{}
		for _, p := range t.Processes() {
			class, named := classes[p.PID]
			if !named {
				class = Class{Role: "tester"}
			}
			out[p.PID] = class
		}
		return out
	}
}

func agentOf(role string) Class {
	return Class{Role: role, Protected: true, Session: true, Agent: true}
}

func spared(role string) Class { return Class{Role: role, Protected: true} }

func agentProcess(pid int, anon uint64) fakeProcess {
	return fakeProcess{pid: pid, ppid: 1, name: "omp", args: []string{"omp", "--mode", "rpc"}, anon: anon}
}

func agentHarness(t *testing.T, pod *fakePod, classes map[int]Class, roles ...string) *harness {
	t.Helper()
	h := newIssueHarness(t, pod, classifyAgents(classes))
	for _, role := range roles {
		h.g.Apply(role, harnessWire, true)
	}
	return h
}

func baseStay(h *harness) {
	h.t.Helper()
	h.pod.setAnon(3100 * mib)
	h.run()
	h.tick()
}

func requireAgentKill(h *harness, i, pid int, role string, size, reading uint64) {
	h.t.Helper()
	requireChosenKill(h, i, pid, role, size, reading, ruleAgent, shimwire.MemoryKillCauseGuardAgent)
}

func requireChosenKill(h *harness, i, pid int, role string, size, reading uint64, rule string, cause shimwire.MemoryKillCause) {
	h.t.Helper()
	kills := h.killed()
	if i >= len(kills) {
		h.t.Fatalf("the guard reported %d kills, want a kill %d of pid %d; the log:\n%s", len(kills), i, pid, strings.Join(h.log.all(), "\n"))
	}
	k := kills[i]
	if k.PID != pid || k.Role != role || k.Rule != rule || k.Sizes != sizesReading || k.Cause != cause ||
		k.SizeBytes != size || k.ReadingBytes != reading {
		h.t.Fatalf("kill %d is %+v, want pid %d of %s at size %d and reading %d, rule %s, sizes reading, cause %q",
			i, k, pid, role, size, reading, rule, cause)
	}
	if err := k.Validate(); err != nil {
		h.t.Fatalf("kill %d's report does not validate: %v", i, err)
	}
	prefix := fmt.Sprintf("%sended pid=%d role=%s size=%d reading=%d ", linePrefix, pid, role, size, reading)
	ruleField := fmt.Sprintf(" rule=%s sizes=reading less_parent=0 new_read=- ", rule)
	ended := h.log.with(fmt.Sprintf("ended pid=%d ", pid))
	if len(ended) == 1 {
		if fields, _, _ := strings.Cut(ended[0], ` executable="`); strings.HasPrefix(fields, prefix) &&
			strings.Contains(fields, ruleField) && strings.Contains(fields, " first=yes") {
			return
		}
	}
	h.t.Fatalf("the ended lines of pid %d are %q, want one to start %q and name rule=%s sizes=reading first=yes", pid, ended, prefix, rule)
}

func requireGaveUp(h *harness, reason string) {
	h.t.Helper()
	h.requireKilled()
	if stopped := h.log.with("stopped for this rise reason=" + reason + " "); len(stopped) != 1 {
		h.t.Fatalf("the stopped lines are %q, want one of reason %s; the log:\n%s", h.log.with("stopped "), reason, strings.Join(h.log.all(), "\n"))
	}
}

func TestMemoryGuardEndsTheAgentThatGrewTheMostWhereWhatItMayEndHoldsLessThanTheFloor(t *testing.T) {
	pod := newFakePod(t)
	tester, reviewer := agentProcess(100, 1500*mib), agentProcess(200, 600*mib)
	pod.add(tester, reviewer,
		fakeProcess{pid: 300, ppid: 100, args: []string{"sleep", "600"}, anon: 100 * mib},
		fakeProcess{pid: 301, ppid: 200, args: []string{"sleep", "600"}, anon: 100 * mib},
	)
	h := agentHarness(t, pod, map[int]Class{100: agentOf("tester"), 200: agentOf("reviewer")}, "tester", "reviewer")
	baseStay(h)
	pod.resize(&tester, 1950*mib)
	pod.resize(&reviewer, 1100*mib)
	pod.setAnon(3500 * mib)
	h.tick()

	h.requireKilled(200)
	requireAgentKill(h, 0, 200, "reviewer", 1100*mib, 3500*mib)
	if stopped := h.log.with("stopped "); len(stopped) != 0 {
		t.Fatalf("the guard wrote the stopped lines %q, want none: it ended the agent in their place", stopped)
	}
}

func TestMemoryGuardEndsTheGrownAgentWhereTheWaitPassedAndTheRiseGoesOn(t *testing.T) {
	for _, tc := range []struct {
		name     string
		passedAt uint64
	}{
		{"below the urgent share", 3600 * mib},
		{"at an urgent reading of the wait that ended nothing", 3800 * mib},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			tester := agentProcess(100, 1500*mib)
			pod.add(tester, fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 600 * mib})
			h := agentHarness(t, pod, map[int]Class{100: agentOf("tester")}, "tester")
			h.signal.onKill = func(pid int) bool {
				pod.remove(pid)
				return true
			}
			baseStay(h)
			pod.resize(&tester, 2100*mib)
			pod.setAnon(3500 * mib)
			h.tick()
			h.requireKilled(300)
			for _, reading := range []uint64{3520, 3540, 3560} {
				pod.setAnon(reading * mib)
				h.tick()
				h.requireKilled(300)
			}
			pod.setAnon(tc.passedAt)
			h.tickAfter(harnessStart.Wait)

			h.requireKilled(300, 100)
			requireAgentKill(h, 1, 100, "tester", 2100*mib, tc.passedAt)
			if stopped := h.log.with("stopped "); len(stopped) != 0 {
				t.Fatalf("the guard wrote the stopped lines %q, want none: it ended the agent in their place", stopped)
			}
		})
	}
}

func TestMemoryGuardEndsTheGrownAgentWhereTheWaitPassedWhileFlatCommandsHoldTheFloor(t *testing.T) {
	pod := newFakePod(t)
	tester := agentProcess(100, 1500*mib)
	pod.add(tester,
		fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 700 * mib},
		fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "a.py"}, anon: 300 * mib},
		fakeProcess{pid: 302, ppid: 100, args: []string{"python3", "b.py"}, anon: 300 * mib},
	)
	h := agentHarness(t, pod, map[int]Class{100: agentOf("tester")}, "tester")
	h.signal.onKill = func(pid int) bool {
		pod.remove(pid)
		return true
	}
	baseStay(h)
	pod.resize(&tester, 2000*mib)
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300)
	h.tick()
	h.requireKilled(300)
	h.tickAfter(harnessStart.Wait)

	h.requireKilled(300, 100)
	requireAgentKill(h, 1, 100, "tester", 2000*mib, 3500*mib)
	if stopped := h.log.with("stopped "); len(stopped) != 0 {
		t.Fatalf("the guard wrote the stopped lines %q, want none", stopped)
	}
}

func TestMemoryGuardNeverEndsAProtectedProcessThatIsNoAgentWhateverItGrew(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"a Claude Code bridge, a Legion process", []string{"legion", "claude-bridge", "--", "claude", "-p"}},
		{"the test database", []string{"postgres", "-D", "/var/run/legion/roles/test-pg/data"}},
		{"a role-init", []string{"legion", "launcher", "role-init", "--role", "tester"}},
		{"a shim", []string{"legion", "worker-shim", "--connect", "tcp://daemon"}},
		{"an Oh My Pi helper", []string{"omp", "__omp_worker_daemon_broker"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			grower := fakeProcess{pid: 400, ppid: 1, args: tc.args, anon: 300 * mib}
			pod.add(agentProcess(100, 1500*mib), grower, fakeProcess{pid: 300, ppid: 100, args: []string{"sleep", "600"}, anon: 100 * mib})
			h := agentHarness(t, pod, map[int]Class{100: agentOf("tester"), 400: spared("tester")}, "tester")
			baseStay(h)
			pod.resize(&grower, 300*mib+820*mib)
			pod.setAnon(3500 * mib)
			h.tick()
			requireGaveUp(h, reasonNothingToEnd)
		})
	}
}

func TestMemoryGuardEndsAnAgentThatGrewByTheFloorAndNotOneByteLess(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit uint64
		floor uint64
		ended bool
	}{
		{"grown by the floor", 4000 * mib, 400 * mib, true},
		{"grown by the floor less one byte", 4000*mib + 10, 400*mib + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := share(tc.limit, harnessStart.FloorPercent); got != tc.floor {
				t.Fatalf("the floor at a limit of %d is %d, want %d", tc.limit, got, tc.floor)
			}
			pod := newFakePod(t)
			pod.setLimit(strconv.FormatUint(tc.limit, 10))
			tester := agentProcess(100, 1500*mib)
			pod.add(tester, fakeProcess{pid: 300, ppid: 100, args: []string{"sleep", "600"}, anon: 100 * mib})
			h := agentHarness(t, pod, map[int]Class{100: agentOf("tester")}, "tester")
			baseStay(h)
			pod.resize(&tester, 1500*mib+400*mib)
			pod.setAnon(3500 * mib)
			h.tick()
			if !tc.ended {
				requireGaveUp(h, reasonNothingToEnd)
				return
			}
			h.requireKilled(100)
			requireAgentKill(h, 0, 100, "tester", 1900*mib, 3500*mib)
		})
	}
}

func TestMemoryGuardCountsAnAgentsHeldMemfdAtItsBaseAndAtTheDecision(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit uint64
		ended bool
	}{
		{"grown by the floor", 4000 * mib, true},
		{"grown by the floor less one byte", 4000*mib + 10, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.setLimit(strconv.FormatUint(tc.limit, 10))
			held := pod.memfd("agent-held", 512*mib)
			pod.setShmem(600 * mib)
			tester := agentProcess(100, 1500*mib)
			tester.fds = []string{held.path}
			pod.add(tester, fakeProcess{pid: 300, ppid: 100, args: []string{"sleep", "600"}, anon: 100 * mib})
			h := agentHarness(t, pod, map[int]Class{100: agentOf("tester")}, "tester")
			baseStay(h)
			if base := h.g.agentBases[procKey{pid: 100, start: 1000}]; base != 1500*mib+512*mib {
				t.Fatalf("the agent's base is %d, want %d, its anonymous memory and its memfd", base, 1500*mib+512*mib)
			}
			pod.resize(&tester, 1500*mib+400*mib)
			pod.setAnon(3500 * mib)
			h.tick()
			if !tc.ended {
				requireGaveUp(h, reasonNothingToEnd)
				return
			}
			h.requireKilled(100)
			requireAgentKill(h, 0, 100, "tester", 1900*mib+512*mib, 3500*mib)
		})
	}
}

func TestMemoryGuardChargesNoAgentForAMemfdAHelperMapsAfterTheBase(t *testing.T) {
	pod := newFakePod(t)
	tester := agentProcess(100, 1500*mib)
	helper := fakeProcess{pid: 101, ppid: 100, args: []string{"omp", "__omp_worker_daemon_broker"}, anon: 50 * mib}
	pod.add(tester, helper, fakeProcess{pid: 300, ppid: 100, args: []string{"sleep", "600"}, anon: 100 * mib})
	h := agentHarness(t, pod, map[int]Class{100: agentOf("tester"), 101: spared("tester")}, "tester")
	baseStay(h)
	shared := pod.memfd("pool", 500*mib)
	pod.setShmem(600 * mib)
	tester.fds = []string{shared.path}
	helper.mapped, helper.mappedRss = shared, 500*mib
	pod.add(tester, helper)
	pod.setAnon(3500 * mib)
	h.tick()
	requireGaveUp(h, reasonNothingToEnd)
}

func TestMemoryGuardEndsNoAgentThatNoScanOfTheStayRead(t *testing.T) {
	for _, tc := range []struct {
		name string
		stay func(h *harness)
	}{
		{"the stay's scan still running", func(h *harness) {
			hold := holdScan(h)
			h.pod.setAnon(2000 * mib)
			h.run()
			h.tick()
			hold.arm(h)
			h.pod.setAnon(3100 * mib)
			h.tick()
			hold.reached(h.t)
		}},
		{"no scan started in the stay", func(h *harness) {
			h.pod.setAnon(2000 * mib)
			h.run()
			h.tick()
		}},
		{"the stay's scan did not read the agent", func(h *harness) {
			unread := agentProcess(100, 1500*mib)
			unread.unreadableSmaps = true
			h.pod.add(unread)
			baseStay(h)
		}},
		{"the base scan a stay's that ended", func(h *harness) {
			baseStay(h)
			h.pod.setAnon(2000 * mib)
			h.tick()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.add(agentProcess(100, 1500*mib), fakeProcess{pid: 300, ppid: 100, args: []string{"sleep", "600"}, anon: 100 * mib})
			h := agentHarness(t, pod, map[int]Class{100: agentOf("tester")}, "tester")
			tc.stay(h)
			pod.add(agentProcess(100, 2100*mib))
			pod.setAnon(3500 * mib)
			h.tick()
			requireGaveUp(h, reasonNothingToEnd)
		})
	}
}

func TestMemoryGuardEndsOneAgentAtAReadingAndDecidesAgainAtTheNext(t *testing.T) {
	pod := newFakePod(t)
	tester, reviewer := agentProcess(100, 1500*mib), agentProcess(200, 1000*mib)
	pod.add(tester, reviewer, fakeProcess{pid: 300, ppid: 100, args: []string{"sleep", "600"}, anon: 100 * mib})
	h := agentHarness(t, pod, map[int]Class{100: agentOf("tester"), 200: agentOf("reviewer")}, "tester", "reviewer")
	h.signal.onKill = exitFreeing(pod, 100*mib)
	baseStay(h)
	pod.resize(&tester, 2100*mib)
	pod.resize(&reviewer, 1500*mib)
	pod.setAnon(3700 * mib)
	h.tick()
	h.requireKilled(100)
	requireAgentKill(h, 0, 100, "tester", 2100*mib, 3700*mib)

	h.tick()
	h.requireKilled(100, 200)
	requireAgentKill(h, 1, 200, "reviewer", 1500*mib, 3600*mib)
}

func TestMemoryGuardEndsACommandAndNoAgentWhereWhatItMayEndHoldsTheFloor(t *testing.T) {
	pod := newFakePod(t)
	tester := agentProcess(100, 1500*mib)
	pod.add(tester, fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "build.py"}, anon: 600 * mib})
	h := agentHarness(t, pod, map[int]Class{100: agentOf("tester")}, "tester")
	baseStay(h)
	pod.resize(&tester, 2100*mib)
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300)
	if k := h.killed()[0]; k.Rule == ruleAgent || k.Cause != shimwire.MemoryKillCauseGuard {
		t.Fatalf("the command's kill is %+v, want a rule of the order of ends and the guard's own cause", k)
	}
}

func TestMemoryGuardEndsNoAgentWhereTheNewestAcknowledgementLacksAgentKills(t *testing.T) {
	for _, tc := range []struct {
		name string
		acks func(g *Guard)
	}{
		{"no acknowledgement of the role", func(*Guard) {}},
		{"an earlier one carried it and the newest does not", func(g *Guard) {
			g.Apply("tester", harnessWire, true)
			g.Apply("tester", harnessWire, false)
		}},
		{"another role's alone carries it", func(g *Guard) {
			g.Apply("tester", harnessWire, false)
			g.Apply("reviewer", harnessWire, true)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			tester := agentProcess(100, 1500*mib)
			pod.add(tester, fakeProcess{pid: 300, ppid: 100, args: []string{"sleep", "600"}, anon: 100 * mib})
			h := agentHarness(t, pod, map[int]Class{100: agentOf("tester")})
			tc.acks(h.g)
			baseStay(h)
			pod.resize(&tester, 2100*mib)
			pod.setAnon(3500 * mib)
			h.tick()
			requireGaveUp(h, reasonNothingToEnd)
			if settings := h.log.with("settings "); len(settings) != 0 {
				t.Fatalf("the acknowledgements wrote the settings lines %q, want none: they carried the settings the guard runs by", settings)
			}
		})
	}
}

func TestMemoryGuardEndsNoAgentWhereItIsNoIssuePods(t *testing.T) {
	pod := newFakePod(t)
	tester := agentProcess(100, 1500*mib)
	pod.add(tester, fakeProcess{pid: 300, ppid: 100, args: []string{"sleep", "600"}, anon: 100 * mib})
	h := newHarness(t, pod, classifyAgents(map[int]Class{100: agentOf("tester")}))
	h.g.Apply("tester", harnessWire, true)
	baseStay(h)
	pod.resize(&tester, 2100*mib)
	pod.setAnon(3500 * mib)
	h.tick()
	requireGaveUp(h, reasonNothingToEnd)
}
