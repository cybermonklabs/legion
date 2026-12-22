package memoryguard

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// The tests of the agent rule: in an issue pod, where the guard would give a rise up, it ends the
// role's agent that grew the most since the stay's base scan, by the floor or more, one at a
// reading, and only for a role whose newest acknowledgement carried AgentKills (endAgent). The
// readings are around harnessStart's: at podLimit its mark is 3481.6 MiB, its band starts at 3072
// MiB, its floor is 409.6 MiB and its urgent share is 3788.8 MiB.

// harnessWire is harnessStart as an acknowledgement carries it, so an acknowledgement of it changes
// no setting and writes no settings line.
var harnessWire = &shimwire.LauncherMemoryGuard{ActPercent: 85, FloorPercent: 10, WaitSeconds: 5, IntervalMilliseconds: 100}

// classifyAgents is a classifier that gives each process classes names its class there and every
// other process the role tester, unprotected.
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

// agentOf is the class of role's agent: protected, a session process and the agent.
func agentOf(role string) Class {
	return Class{Role: role, Protected: true, Session: true, Agent: true}
}

// spared is the class of a protected process of role that is no agent.
func spared(role string) Class { return Class{Role: role, Protected: true} }

// agentProcess is an Oh My Pi process of pid holding anon bytes.
func agentProcess(pid int, anon uint64) fakeProcess {
	return fakeProcess{pid: pid, ppid: 1, name: "omp", args: []string{"omp", "--mode", "rpc"}, anon: anon}
}

// agentHarness is an issue pod's guard over pod classified by classes, each of roles answered with
// an acknowledgement of harnessWire that carries AgentKills.
func agentHarness(t *testing.T, pod *fakePod, classes map[int]Class, roles ...string) *harness {
	t.Helper()
	h := newIssueHarness(t, pod, classifyAgents(classes))
	for _, role := range roles {
		h.g.Apply(role, harnessWire, true)
	}
	return h
}

// baseStay runs h with its pod at 3100 MiB, in the band: that first reading is the stay's first,
// whose band scan is the stay's first finished scan, and the reading after it, there too, takes
// that scan's line and keeps from it each agent's base (keepAgentBases).
func baseStay(h *harness) {
	h.t.Helper()
	h.pod.setAnon(3100 * mib)
	h.run()
	h.tick()
}

// requireAgentKill fails unless h's guard's kill i is of pid, the agent of role, at size and
// reading, by the agent rule: its ended line names rule=agent with the reading's sizes, and its
// report carries the guard-agent cause with the role.
func requireAgentKill(h *harness, i, pid int, role string, size, reading uint64) {
	h.t.Helper()
	requireChosenKill(h, i, pid, role, size, reading, ruleAgent, shimwire.MemoryKillCauseGuardAgent)
}

// requireChosenKill fails unless h's guard's kill i is of pid, of role, at size and reading, by
// rule with the reading's sizes and cause: its report validates and carries those fields, and its
// one ended line starts with those fields and names rule and sizes=reading, and first=yes, the
// reading's one kill. The line is found by pid, since a kill before it whose report the sink was
// not handed, of a process of a warm-up set, has a line of its own.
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
		// The fields before the executable, whose name may hold any text.
		if fields, _, _ := strings.Cut(ended[0], ` executable="`); strings.HasPrefix(fields, prefix) &&
			strings.Contains(fields, ruleField) && strings.Contains(fields, " first=yes") {
			return
		}
	}
	h.t.Fatalf("the ended lines of pid %d are %q, want one to start %q and name rule=%s sizes=reading first=yes", pid, ended, prefix, rule)
}

// requireGaveUp fails unless h's guard ended nothing and wrote one stopped line, of reason.
func requireGaveUp(h *harness, reason string) {
	h.t.Helper()
	h.requireKilled()
	if stopped := h.log.with("stopped for this rise reason=" + reason + " "); len(stopped) != 1 {
		h.t.Fatalf("the stopped lines are %q, want one of reason %s; the log:\n%s", h.log.with("stopped "), reason, strings.Join(h.log.all(), "\n"))
	}
}

// The agent rule, at act: where the processes the guard may end hold less than the floor between
// them, it ends the agent that grew the most since the stay's base scan, by the floor or more,
// though another agent is larger. The tester's agent grew by 450 MiB to 1950 MiB and the
// reviewer's by 500 MiB to 1100 MiB; the commands hold 200 MiB. The reviewer's agent is ended by
// the agent rule, its report's cause guard-agent, and the guard gives the rise up nowhere.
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

// The agent rule, at decideWait: where the wait after a kill has passed and the reading has not
// fallen, the guard ends the agent that grew by the floor or more since the stay's base scan.
// The first kill ends the one command, which frees nothing; the reading goes on rising, and at the
// reading the wait passes at, below the urgent share or at an urgent reading of the wait whose
// reads again end nothing, the guard ends the tester's agent, grown by 600 MiB, and writes no
// stopped line.
func TestMemoryGuardEndsTheGrownAgentWhereTheWaitPassedAndTheRiseGoesOn(t *testing.T) {
	for _, tc := range []struct {
		name string
		// passedAt is the reading the wait passes at.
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

// The agent rule, at decideWait whatever the commands hold: after the first kill, the commands the
// guard may end hold 600 MiB, more than the floor, and none of them grew since the kill. The wait
// passes with the reading not fallen, and the guard ends the agent that grew by 500 MiB, not a
// command, since none of them is chosen there and that is where it would give the rise up.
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

// The agent rule: the guard never ends a protected process that is no agent, whatever it grew: a
// Legion process such as a Claude Code bridge, the test database, a role-init, a shim and an Oh My
// Pi helper, each protected and not the agent, grown by twice the floor since the stay's base
// scan while the commands hold less than the floor and the role's agent stays flat. The guard
// ends none and gives the rise up with its stopped line.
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
			// Twice the floor, 819.2 MiB, and more.
			pod.resize(&grower, 300*mib+820*mib)
			pod.setAnon(3500 * mib)
			h.tick()
			requireGaveUp(h, reasonNothingToEnd)
		})
	}
}

// The agent rule: an agent that grew by the floor is ended, and one that grew by one byte less is
// not. The agent grows by 400 MiB in both: at a limit of 4000 MiB the floor is 400 MiB, and ten
// bytes more of limit make it 400 MiB and one byte, one byte more than the growth.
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

// The agent rule: an agent's size is counted alike at its base and at the decision, as a scan of
// every process counts it, a memfd it holds by a descriptor and that no process maps among it. The
// agent holds a 512 MiB memfd it does not map, unchanged, and its anonymous memory grows by 400
// MiB: at a floor of 400 MiB it is ended, at its size with the memfd, and at a floor one byte
// higher it is not. Were the memfd counted at one of the two and not the other, the growth would
// read 912 MiB, or less than nothing.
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

// The agent rule: a memfd a helper maps after the stay's base scan counts through the helper's
// mapping, and not for the agent that holds it by a descriptor alone: the helper maps a new memfd
// of 500 MiB, more than the floor, which the agent also holds open, and the agent's own memory
// stays flat. No agent is ended, and the guard gives the rise up.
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

// The agent rule: an agent no scan of the stay read has no base, and the guard never ends it, since
// no base is 0, a previous stay's or a later reading's: where the stay's first scan is still
// running at the reading the guard would give the rise up at, where no scan has started in the
// stay (the reading crossed the whole band in one interval, and the hour scan of the guard's first
// reading started below it), where the stay's base scan did not read the agent, and where the base
// scan was a stay's that ended below the band. The agent has grown by 600 MiB each time, and the
// guard gives the rise up.
func TestMemoryGuardEndsNoAgentThatNoScanOfTheStayRead(t *testing.T) {
	for _, tc := range []struct {
		name string
		// stay brings h to the reading before the one at the mark, its agent, pid 100, at 1500 MiB
		// or unread.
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

// The agent rule: the guard ends one agent at a reading and decides again at the next. Both agents
// grew by more than the floor; the reading ends the tester's, which grew the most, alone. Its end
// lowers the reading, still at or above the mark, and at the next reading the commands still hold
// less than the floor, so the guard ends the reviewer's agent there.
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

// The agent rule: where the processes the guard may end hold the floor, it ends one of them by its
// present order, and not the agent, though the agent grew by more than the floor.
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

// The agent rule: the guard ends an agent only for a role whose newest acknowledgement carried
// AgentKills: with no acknowledgement of the role yet, with an earlier one that carried it and a
// newer one that does not, and with another role's alone carrying it, the tester's agent, grown by
// 600 MiB, is not ended, and the guard gives the rise up. An acknowledgement that changes only
// AgentKills writes no settings line.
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

// The agent rule holds in an issue pod alone: a guard that is no issue pod's (Config.IssuePod
// false, the controller pod's) ends no agent, though its role's acknowledgement carries AgentKills
// and the agent grew by 600 MiB, and gives the rise up.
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
