package memoryguard

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

// The tests of the steps after a give-up: in an issue pod, a guard that gave a rise up acts again,
// while the reading stays at or above the mark, at each reading 1% of the limit or more above the
// lowest reading since the give-up. It ends, in this order, the first of its present order of ends
// where what it may end holds the floor; else the process it may end that grew the most since the
// give-up, by 1% of the limit or more (rule=since-stop); else a role's grown agent (rule=agent);
// and else it gives the rise up again and measures the next step from that reading (actAfterStop).
// The pod's limit is stepLimit, whose 1% is a whole number of the kB a meminfo reading gives.

// stepLimit is the limit these tests give their pod, 4000 MiB: at harnessStart's settings its
// mark is 3400 MiB, its band starts at 3000 MiB, its floor is 400 MiB and its urgent share is 3700
// MiB, and 1% of it, the step after a give-up, is oneStep.
const stepLimit = 4000 * mib

// oneStep is 1% of stepLimit, 40 MiB exactly.
const oneStep = stepLimit / 100

// afterGiveUp is an issue pod's guard over pod, at stepLimit and classified by classify, whose first
// reading, 3500 MiB, gave the rise up with reason nothing to end, what it may end holding less than
// the floor: it fails the test unless that reading ended nothing and wrote the one stopped line.
// before has the harness set up before the guard runs.
func afterGiveUp(t *testing.T, pod *fakePod, classify Classifier, before func(h *harness)) *harness {
	t.Helper()
	pod.setLimit(strconv.FormatUint(stepLimit, 10))
	pod.setAnon(3500 * mib)
	h := newIssueHarness(t, pod, classify)
	if before != nil {
		before(h)
	}
	h.run()
	requireGaveUp(h, reasonNothingToEnd)
	return h
}

// stepCommand is a process of pid, a child of the agent, that the guard may end, holding anon bytes.
func stepCommand(pid int, anon uint64) fakeProcess {
	return fakeProcess{pid: pid, ppid: 100, args: []string{"python3", "work" + strconv.Itoa(pid) + ".py"}, anon: anon}
}

// garbleStat writes pid's stat as one that does not parse, so a scan counts pid unread and lists no
// process, no start time, under it (Table.unread), until the process is written again.
func garbleStat(pod *fakePod, pid int) {
	pod.t.Helper()
	pod.writeWhole(filepath.Join(pod.proc, strconv.Itoa(pid), "stat"), strconv.Itoa(pid)+" no command name\n")
}

// loopReads counts the smaps reads of reads that the guard's loop made (size), its assessments'
// among them, and not a scan of every process.
func loopReads(reads []smapsReadAt) int {
	n := 0
	for _, r := range reads {
		if !r.scan {
			n++
		}
	}
	return n
}

// readAndTick sets the pod's reading to anon and lets h's guard take it.
func readAndTick(h *harness, anon uint64) {
	h.t.Helper()
	h.pod.setAnon(anon)
	h.tick()
}

// requireSinceStopKill fails unless h's guard's kill i is of pid, a command of the role tester, at
// size and reading, by the rule of what grew since the give-up: its ended line names
// rule=since-stop with the reading's sizes, and its report carries the guard's own cause.
func requireSinceStopKill(h *harness, i, pid int, size, reading uint64) {
	h.t.Helper()
	requireChosenKill(h, i, pid, "tester", size, reading, ruleSinceStop, shimwire.MemoryKillCauseGuard)
}

// A pod at rest above the mark: after the give-up the reading moves up and down by less than 1% of
// the limit from the lowest since it, for 30 seconds of readings, and the guard assesses nothing,
// so it reads no smaps on its loop and ends nothing, though a command has grown by 200 MiB that an
// assessment would end. The step is measured from the lowest reading: one 1 KiB under 1% above the
// give-up's, then a dip to 3420 MiB, and then readings up to 1 KiB under 1% above that.
func TestMemoryGuardAfterAGiveUpAssessesNothingWhileTheReadingMovesByLessThanOnePercent(t *testing.T) {
	pod := newFakePod(t)
	grower := stepCommand(300, 100*mib)
	pod.add(agent(3*gib), grower)
	var reads func() []smapsReadAt
	h := afterGiveUp(t, pod, protect("tester", 100), func(h *harness) { reads = recordReads(h) })
	atGiveUp := loopReads(reads())
	pod.resize(&grower, 300*mib)

	readAndTick(h, 3500*mib+oneStep-kib)
	readAndTick(h, 3420*mib)
	for i := range 300 {
		readAndTick(h, 3420*mib+uint64(i%40)*mib+1023*kib)
	}

	if got := loopReads(reads()) - atGiveUp; got != 0 {
		t.Fatalf("after the give-up the guard's loop read %d smaps, want none: no reading was 1%% of the limit above the lowest since it", got)
	}
	h.requireKilled()
	if stopped := h.log.with("stopped "); len(stopped) != 1 {
		t.Fatalf("the stopped lines are %q, want the give-up's alone", stopped)
	}
}

// The step is 1% of the limit or more. A reading 1 KiB under 1% above the lowest reading since the
// give-up assesses nothing, and one exactly 1% above it assesses the pod: the command there grew by
// exactly 1% of the limit since the give-up, and the guard ends it.
func TestMemoryGuardAfterAGiveUpAssessesAtExactlyOnePercent(t *testing.T) {
	pod := newFakePod(t)
	grower := stepCommand(300, 100*mib)
	pod.add(agent(3*gib), grower)
	var reads func() []smapsReadAt
	h := afterGiveUp(t, pod, protect("tester", 100), func(h *harness) { reads = recordReads(h) })
	atGiveUp := loopReads(reads())
	pod.resize(&grower, 100*mib+oneStep)

	readAndTick(h, 3500*mib+oneStep-kib)
	if got := loopReads(reads()) - atGiveUp; got != 0 {
		t.Fatalf("1 KiB under 1%% of the limit above the give-up's reading the guard's loop read %d smaps, want none", got)
	}
	h.requireKilled()

	readAndTick(h, 3500*mib+oneStep)
	if !slices.ContainsFunc(reads(), func(r smapsReadAt) bool { return !r.scan && r.pid == 300 && r.killsBefore == 0 }) {
		t.Fatalf("at 1%% of the limit above the give-up's reading the guard's loop read %+v, want the command's smaps read before any kill", reads())
	}
	h.requireKilled(300)
	requireSinceStopKill(h, 0, 300, 100*mib+oneStep, 3500*mib+oneStep)
}

// The step is measured from the lowest reading since the give-up. After the give-up at 3500 MiB the
// reading dips to 3450 MiB, which assesses nothing, and a reading 1 KiB under 1% above the dip
// assesses nothing either; the reading 1% above the dip, 10 MiB under the give-up's, assesses the
// pod and ends the command that grew by 60 MiB since the give-up.
func TestMemoryGuardAfterAGiveUpMeasuresTheStepFromTheLowestReadingSinceIt(t *testing.T) {
	pod := newFakePod(t)
	grower := stepCommand(300, 100*mib)
	pod.add(agent(3*gib), grower)
	var reads func() []smapsReadAt
	h := afterGiveUp(t, pod, protect("tester", 100), func(h *harness) { reads = recordReads(h) })
	atGiveUp := loopReads(reads())
	pod.resize(&grower, 160*mib)

	readAndTick(h, 3450*mib)
	readAndTick(h, 3450*mib+oneStep-kib)
	if got := loopReads(reads()) - atGiveUp; got != 0 {
		t.Fatalf("at the dip and under 1%% of the limit above it the guard's loop read %d smaps, want none", got)
	}
	h.requireKilled()

	readAndTick(h, 3450*mib+oneStep)
	h.requireKilled(300)
	requireSinceStopKill(h, 0, 300, 160*mib, 3450*mib+oneStep)
}

// The first choice: where the processes the guard may end hold the floor at the step, it ends the
// first of its present order of ends, as at any reading at the mark (act), and not the process that
// grew the most since the give-up. At the give-up pid 300 held 350 MiB and pid 301 30 MiB, under the
// floor of 400 MiB; at the step pid 301 has grown by 60 MiB and together they hold 440 MiB. Every
// process is new to the guard's reads, which the give-up let go of, so the order ends the largest,
// pid 300, by its tier of the new.
func TestMemoryGuardAfterAGiveUpEndsByItsPresentOrderWhereWhatItMayEndHoldsTheFloor(t *testing.T) {
	pod := newFakePod(t)
	large, grown := stepCommand(300, 350*mib), stepCommand(301, 30*mib)
	pod.add(agent(3*gib), large, grown)
	h := afterGiveUp(t, pod, protect("tester", 100), nil)
	pod.resize(&grown, 90*mib)

	readAndTick(h, 3500*mib+oneStep)
	h.requireKilled(300)
	requireChosenBy(h, 300, ruleNew, sizesReading)
}

// The second choice: where what the guard may end holds less than the floor at the step, it ends
// the process it may end that grew the most since the give-up, by 1% of the limit or more, whatever
// the others hold: pid 301 grew by 60 MiB, pid 300 by 45 MiB to a larger size, and pid 302, the
// largest, not at all. Its line names rule=since-stop with the reading's sizes, and its scan of
// every process follows (trigger kill). The wait after a kill follows it: at the next reading,
// higher still, the killed process has not exited, and the guard ends nothing more and gives
// nothing up.
func TestMemoryGuardAfterAGiveUpEndsTheCommandThatGrewOnePercentSinceIt(t *testing.T) {
	pod := newFakePod(t)
	less, most, flat := stepCommand(300, 100*mib), stepCommand(301, 20*mib), stepCommand(302, 150*mib)
	pod.add(agent(3*gib), less, most, flat)
	h := afterGiveUp(t, pod, protect("tester", 100), nil)
	pod.resize(&less, 145*mib)
	pod.resize(&most, 80*mib)

	readAndTick(h, 3500*mib+oneStep)
	stepAt := stamp(h.clock.Now())
	h.requireKilled(301)
	requireSinceStopKill(h, 0, 301, 80*mib, 3500*mib+oneStep)

	readAndTick(h, 3600*mib)
	h.requireKilled(301)
	if stopped := h.log.with("stopped "); len(stopped) != 1 {
		t.Fatalf("the stopped lines are %q, want the give-up's alone: the wait after the kill goes on", stopped)
	}
	if kills := withTrigger(processesLines(t, h), triggerKill); len(kills) != 1 || kills[0].at != stepAt || kills[0].reading != 3500*mib+oneStep {
		t.Fatalf("the kill's processes lines are %+v, want one, started at the step's reading %d at %s", kills, 3500*mib+oneStep, stepAt)
	}
}

// A process that started after the give-up, which the give-up's table did not list, counts its
// whole size as its growth since the give-up: pid 400, of 50 MiB, grew more than pid 300, which
// grew by 45 MiB to a larger size, and the guard ends pid 400.
func TestMemoryGuardAfterAGiveUpCountsAProcessStartedSinceItByItsWholeSize(t *testing.T) {
	pod := newFakePod(t)
	older := stepCommand(300, 100*mib)
	pod.add(agent(3*gib), older)
	h := afterGiveUp(t, pod, protect("tester", 100), nil)
	pod.resize(&older, 145*mib)
	pod.add(stepCommand(400, 50*mib))

	readAndTick(h, 3500*mib+oneStep)
	h.requireKilled(400)
	requireSinceStopKill(h, 0, 400, 50*mib, 3500*mib+oneStep)
}

// The second choice never chooses a process the step's assessment could not read. Pid 300 grew by
// 200 MiB since the give-up, and its smaps does not read at the step. Beside pid 301, which grew by
// 45 MiB and reads, the guard ends pid 301; alone, it ends nothing and gives the rise up again, its
// stopped line, past the minute, naming pid 300 among the processes it could not read.
func TestMemoryGuardAfterAGiveUpChoosesNoProcessItCouldNotRead(t *testing.T) {
	t.Run("beside a readable grower", func(t *testing.T) {
		pod := newFakePod(t)
		unread, readable := stepCommand(300, 100*mib), stepCommand(301, 50*mib)
		pod.add(agent(3*gib), unread, readable)
		h := afterGiveUp(t, pod, protect("tester", 100), nil)
		unread.unreadableSmaps = true
		pod.resize(&unread, 300*mib)
		pod.resize(&readable, 95*mib)

		readAndTick(h, 3500*mib+oneStep)
		h.requireKilled(301)
		requireSinceStopKill(h, 0, 301, 95*mib, 3500*mib+oneStep)
	})

	t.Run("alone", func(t *testing.T) {
		pod := newFakePod(t)
		unread := stepCommand(300, 100*mib)
		pod.add(agent(3*gib), unread)
		h := afterGiveUp(t, pod, protect("tester", 100), nil)
		unread.unreadableSmaps = true
		pod.resize(&unread, 300*mib)

		pod.setAnon(3500*mib + oneStep)
		h.tickAfter(stoppedEvery)
		h.requireKilled()
		stopped := h.log.with("stopped for this rise reason=nothing to end ")
		if len(stopped) != 2 || !strings.HasSuffix(stopped[1], " left_out=0 unread_processes=300") {
			t.Fatalf("the stopped lines are %q, want a second one, of the step, naming pid 300 alone as unread", stopped)
		}
	})
}

// The second choice's base: a process the give-up's table listed and whose size the give-up did not
// read has no base, and the second choice does not choose it, rather than count its size from 0.
// Pid 500, 150 MiB, did not read at the give-up, its smaps or its stat, so no start time; at the
// step it reads, unchanged and larger than pids 300 and 301, which grew by 45 and 60 MiB, and the
// guard ends pid 301.
func TestMemoryGuardAfterAGiveUpGivesNoBaseToAProcessUnreadAtTheGiveUp(t *testing.T) {
	for _, tc := range []struct {
		name string
		// unread makes fp, pid 500, unread at the give-up.
		unread func(pod *fakePod, fp fakeProcess)
	}{
		{"its smaps unread at the give-up", func(pod *fakePod, fp fakeProcess) {
			fp.unreadableSmaps = true
			pod.add(fp)
		}},
		{"its stat unread at the give-up, so no start time", func(pod *fakePod, _ fakeProcess) { garbleStat(pod, 500) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			unchanged, less, most := stepCommand(500, 150*mib), stepCommand(300, 50*mib), stepCommand(301, 20*mib)
			pod.add(agent(3*gib), unchanged, less, most)
			tc.unread(pod, unchanged)
			h := afterGiveUp(t, pod, protect("tester", 100), nil)
			pod.add(unchanged)
			pod.resize(&less, 95*mib)
			pod.resize(&most, 80*mib)

			readAndTick(h, 3500*mib+oneStep)
			h.requireKilled(301)
			requireSinceStopKill(h, 0, 301, 80*mib, 3500*mib+oneStep)
		})
	}
}

// By the same rule: a pid the give-up's table listed with another start time is a process that
// started after the give-up, of base 0. Pid 500's stat read at the give-up and its smaps did not;
// at the step that pid is a new process, of another start time, holding 70 MiB, more than pid 300
// grew, and the guard ends it. Where the give-up read no stat for pid 500, so no start time, the
// new process has no base, and the guard ends pid 300.
func TestMemoryGuardAfterAGiveUpCountsAPidUsedAgainFromZero(t *testing.T) {
	for _, tc := range []struct {
		name string
		// unread makes fp, pid 500, unread at the give-up.
		unread func(pod *fakePod, fp fakeProcess)
		ended  int
		size   uint64
	}{
		{"its stat read at the give-up", func(pod *fakePod, fp fakeProcess) {
			fp.unreadableSmaps = true
			pod.add(fp)
		}, 500, 70 * mib},
		{"its stat unread at the give-up", func(pod *fakePod, _ fakeProcess) { garbleStat(pod, 500) }, 300, 95 * mib},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			first, less := fakeProcess{pid: 500, ppid: 100, start: 5000, args: []string{"python3", "first.py"}, anon: 150 * mib}, stepCommand(300, 50*mib)
			pod.add(agent(3*gib), first, less)
			tc.unread(pod, first)
			h := afterGiveUp(t, pod, protect("tester", 100), nil)
			pod.add(fakeProcess{pid: 500, ppid: 100, start: 6000, args: []string{"python3", "second.py"}, anon: 70 * mib})
			pod.resize(&less, 95*mib)

			readAndTick(h, 3500*mib+oneStep)
			h.requireKilled(tc.ended)
			requireSinceStopKill(h, 0, tc.ended, tc.size, 3500*mib+oneStep)
		})
	}
}

// By the same rule: a process that was protected at the give-up has no base. Pid 600 is protected
// at the give-up and one the guard may end at the step, with the same pid, start time and size,
// 150 MiB, larger than pids 300 and 301, which grew by 45 and 60 MiB: the guard ends pid 301, and
// not pid 600, whose becoming one it may end is no growth.
func TestMemoryGuardAfterAGiveUpGivesNoBaseToAProcessThatWasProtectedAtIt(t *testing.T) {
	var protected atomic.Bool
	protected.Store(true)
	classify := func(t *Table) map[int]Class {
		out := map[int]Class{}
		for _, p := range t.Processes() {
			out[p.PID] = Class{Role: "tester", Protected: p.PID == 100 || p.PID == 600 && protected.Load()}
		}
		return out
	}
	pod := newFakePod(t)
	less, most := stepCommand(300, 50*mib), stepCommand(301, 20*mib)
	pod.add(agent(3*gib), stepCommand(600, 150*mib), less, most)
	h := afterGiveUp(t, pod, classify, nil)
	protected.Store(false)
	pod.resize(&less, 95*mib)
	pod.resize(&most, 80*mib)

	readAndTick(h, 3500*mib+oneStep)
	h.requireKilled(301)
	requireSinceStopKill(h, 0, 301, 80*mib, 3500*mib+oneStep)
}

// The third choice: where what the guard may end holds less than the floor at the step and no
// process it may end grew by 1% of the limit since the give-up, it ends a role's agent, the one that
// grew the most since the stay's base scan, by the floor or more: the agent rule's full floor, 400
// MiB, and not the step. The tester's agent grew by the floor and is ended by the agent rule; grown
// by 399 MiB, ten steps and more, it is not, and the guard gives the rise up again, its stopped line
// past the minute. A command grew by 30 MiB, under the step, in both.
func TestMemoryGuardAfterAGiveUpEndsTheAgentWhereNoCommandGrewAndNotAnAgentUnderTheFloor(t *testing.T) {
	for _, tc := range []struct {
		name   string
		growth uint64
		ended  bool
	}{
		{"an agent grown by the floor", 400 * mib, true},
		{"an agent grown by less than the floor", 399 * mib, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.setLimit(strconv.FormatUint(stepLimit, 10))
			tester, slow := agentProcess(100, 1500*mib), stepCommand(301, 50*mib)
			pod.add(tester, fakeProcess{pid: 300, ppid: 100, args: []string{"sleep", "600"}, anon: 200 * mib}, slow)
			h := agentHarness(t, pod, map[int]Class{100: agentOf("tester")}, "tester")
			baseStay(h)
			readAndTick(h, 3500*mib)
			requireGaveUp(h, reasonNothingToEnd)
			pod.resize(&tester, 1500*mib+tc.growth)
			pod.resize(&slow, 50*mib+30*mib)

			pod.setAnon(3500*mib + oneStep)
			h.tickAfter(stoppedEvery)
			if tc.ended {
				h.requireKilled(100)
				requireAgentKill(h, 0, 100, "tester", 1500*mib+tc.growth, 3500*mib+oneStep)
				return
			}
			h.requireKilled()
			if stopped := h.log.with("stopped for this rise reason=nothing to end "); len(stopped) != 2 {
				t.Fatalf("the stopped lines are %q, want the give-up's and the step's", h.log.with("stopped "))
			}
		})
	}
}

// The second choice goes before the third: where what the guard may end holds less than the floor
// at the step, a command that grew by 1% of the limit since the give-up is ended before a role's
// agent that grew by the floor since the stay's base scan, since after a give-up the guard ends an
// agent only where no process it may end grew by the step. The tester's agent grew by the floor,
// 400 MiB, and the command pid 301 by 60 MiB: the guard ends pid 301 by the rule of what grew
// since the give-up, and not the agent, which costs its role's turn.
func TestMemoryGuardAfterAGiveUpEndsTheCommandThatGrewOnePercentBeforeAGrownAgent(t *testing.T) {
	pod := newFakePod(t)
	pod.setLimit(strconv.FormatUint(stepLimit, 10))
	tester, grower := agentProcess(100, 1500*mib), stepCommand(301, 50*mib)
	pod.add(tester, fakeProcess{pid: 300, ppid: 100, args: []string{"sleep", "600"}, anon: 200 * mib}, grower)
	h := agentHarness(t, pod, map[int]Class{100: agentOf("tester")}, "tester")
	baseStay(h)
	readAndTick(h, 3500*mib)
	requireGaveUp(h, reasonNothingToEnd)
	pod.resize(&tester, 1500*mib+400*mib)
	pod.resize(&grower, 50*mib+60*mib)

	readAndTick(h, 3500*mib+oneStep)
	h.requireKilled(301)
	requireSinceStopKill(h, 0, 301, 110*mib, 3500*mib+oneStep)
}

// A rise in which only spared memory grows gives the rise up again at each step, under the stopped
// line's present bound, and each step is measured from the last. The give-up writes its stopped
// line, left_out=0, and its scan's processes line, trigger stopped; the agent, which the guard
// spares, grows a step at a time, and two steps inside the minute give the rise up with no stopped
// line and no scan; a reading 1% above the give-up's and under 1% above the first step's assesses
// nothing; the next step past the minute writes its line with left_out=2, and its scan's line.
func TestMemoryGuardAfterAGiveUpGivesUpAgainWhereOnlySparedMemoryGrew(t *testing.T) {
	pod := newFakePod(t)
	spared := agent(3 * gib)
	pod.add(spared, stepCommand(300, 100*mib))
	var reads func() []smapsReadAt
	h := afterGiveUp(t, pod, protect("tester", 100), func(h *harness) { reads = recordReads(h) })
	firstStop := stamp(h.clock.Now())
	// stepReads answers whether the reading the agent holds anon at, the pod at reading, read smaps
	// on the guard's loop.
	stepReads := func(anon, reading uint64) bool {
		t.Helper()
		pod.resize(&spared, anon)
		before := loopReads(reads())
		readAndTick(h, reading)
		return loopReads(reads()) > before
	}

	if !stepReads(3*gib+oneStep, 3500*mib+oneStep) {
		t.Fatalf("the first step read no smaps on the guard's loop")
	}
	if stepReads(3*gib+oneStep+20*mib, 3500*mib+oneStep+20*mib) {
		t.Fatalf("a reading 20 MiB above the first step read smaps on the guard's loop, want none: the next step is measured from the last")
	}
	if !stepReads(3*gib+2*oneStep, 3500*mib+2*oneStep) {
		t.Fatalf("the second step read no smaps on the guard's loop")
	}
	pod.resize(&spared, 3*gib+3*oneStep)
	pod.setAnon(3500*mib + 3*oneStep)
	h.tickAfter(stoppedEvery)
	lastStop := stamp(h.clock.Now())
	h.tick()

	h.requireKilled()
	stopped := h.log.with("stopped for this rise reason=nothing to end ")
	if len(stopped) != 2 || !strings.Contains(stopped[0], fmt.Sprintf(" reading=%d ", 3500*mib)) || !strings.Contains(stopped[0], " left_out=0 ") ||
		!strings.Contains(stopped[1], fmt.Sprintf(" reading=%d ", 3500*mib+3*oneStep)) || !strings.Contains(stopped[1], " left_out=2 ") {
		t.Fatalf("the stopped lines are %q, want the give-up's with left_out=0 and the third step's with left_out=2", h.log.with("stopped "))
	}
	if stops := withTrigger(processesLines(t, h), triggerStopped); !slices.Equal(atsOf(stops), []string{firstStop, lastStop}) {
		t.Fatalf("the stopped scans' lines are at %q, want one at the give-up, %s, and one at the third step, %s", atsOf(stops), firstStop, lastStop)
	}
}

// The rise ends when the reading falls below the mark, and the guard lets go of what it kept of the
// give-up there, the lowest reading since it, its sizes and its table. Back at the mark it is an
// armed guard, which ends by its present order with the floor: pid 300 grew by 60 MiB since the
// give-up, and the guard ends nothing and gives the rise up again, measuring from the new give-up,
// where pid 300 held 160 MiB, so its 30 MiB more at the next step is under the step.
func TestMemoryGuardAfterAGiveUpForgetsItsBasesOnceTheReadingFallsBelowTheMark(t *testing.T) {
	pod := newFakePod(t)
	grower := stepCommand(300, 100*mib)
	pod.add(agent(3*gib), grower, stepCommand(301, 50*mib))
	h := afterGiveUp(t, pod, protect("tester", 100), nil)
	if h.g.stop.table == nil || len(h.g.stop.sizes) != 2 || h.g.stop.low != 3500*mib {
		t.Fatalf("at the give-up the guard keeps the table %p, the sizes %v and the lowest reading %d, want its table, the 2 sizes it read and %d",
			h.g.stop.table, h.g.stop.sizes, h.g.stop.low, 3500*mib)
	}

	readAndTick(h, 3390*mib)
	if h.g.stop.table != nil || len(h.g.stop.sizes) != 0 || h.g.stop.low != 0 {
		t.Fatalf("below the mark the guard keeps the table %p, the sizes %v and the lowest reading %d of the give-up, want none",
			h.g.stop.table, h.g.stop.sizes, h.g.stop.low)
	}
	pod.resize(&grower, 160*mib)
	readAndTick(h, 3500*mib)
	h.requireKilled()
	if stopped := h.log.with("stopped "); len(stopped) != 1 || h.g.stop.sizes[procKey{pid: 300, start: 3000}] != 160*mib {
		t.Fatalf("the stopped lines are %q and the give-up's size of pid 300 is %d, want the first give-up's line alone and %d, the new give-up's",
			stopped, h.g.stop.sizes[procKey{pid: 300, start: 3000}], 160*mib)
	}

	pod.resize(&grower, 190*mib)
	readAndTick(h, 3500*mib+oneStep)
	h.requireKilled()
}

// A step after a give-up whose kill is not sent keeps none of the step's reads: the guard stays
// given up, lets go of the sizes the step read and of the stay's first table it set, and keeps the
// give-up, its lowest reading, its sizes and its table, so the next step decides on reads of its
// own. At the step pid 301 has grown by 50 MiB since the give-up and is chosen, and it ends before
// its kill; two readings less than a step above the lowest read nothing. Pids 500 and 400 start
// then, and the next step, at the urgent share, ends pid 500, the largest, which lingers through
// the next reading. Once it has exited, the urgent reading of the wait holds pid 400, flat and of
// 300 MiB, which no step's assessment read before that next step: the stay's first table, that
// step's, lists it, so it did not start during the stay, and the guard does not end it. Were the
// first step's table kept as the stay's, pid 400 would count as started during the stay and end.
func TestMemoryGuardAfterAGiveUpKeepsNoSizeOfAStepWhoseKillIsNotSent(t *testing.T) {
	pod := newFakePod(t)
	grown := stepCommand(301, 50*mib)
	pod.add(agent(3*gib), stepCommand(300, 150*mib), grown)
	h := afterGiveUp(t, pod, protect("tester", 100), func(h *harness) {
		h.signal.onOpen = func(pid int) {
			if pid == grown.pid {
				// Pid 301 ends between the step's assessment and its kill.
				pod.remove(pid)
			}
		}
		// A killed process lingers until the test has it exit.
		h.signal.onKill = func(int) bool { return false }
	})
	giveUp := h.g.stop.table
	pod.resize(&grown, 100*mib)

	readAndTick(h, 3500*mib+oneStep)
	readAndTick(h, 3510*mib)
	readAndTick(h, 3520*mib)
	h.requireKilled()
	if len(h.g.sizes) != 0 || h.g.stayTable != nil {
		t.Errorf("after the step whose kill was not sent the guard keeps the sizes %v and the stay's first table %p, want none", h.g.sizes, h.g.stayTable)
	}
	want := map[procKey]uint64{{pid: 300, start: 3000}: 150 * mib, {pid: 301, start: 3010}: 50 * mib}
	if h.g.phase != stopped || h.g.stop.table != giveUp || h.g.stop.low != 3500*mib || !maps.Equal(h.g.stop.sizes, want) {
		t.Errorf("after the step whose kill was not sent the guard is in phase %d and keeps the table %p, the lowest reading %d and the sizes %v, want it stopped with the give-up's table %p, %d and %v",
			h.g.phase, h.g.stop.table, h.g.stop.low, h.g.stop.sizes, giveUp, 3500*mib, want)
	}

	largest, flat := stepCommand(500, 500*mib), stepCommand(400, 300*mib)
	pod.add(largest, flat)
	readAndTick(h, 3700*mib)
	h.requireKilled(largest.pid)
	readAndTick(h, 3700*mib)
	h.requireKilled(largest.pid)
	h.signal.exit(largest.pid)
	pod.remove(largest.pid)
	readAndTick(h, 3700*mib)
	h.requireKilled(largest.pid)
}

// The steps after a give-up hold in an issue pod alone: a guard that is no issue pod's
// (Config.IssuePod false, the controller pod's) acts on nothing after a give-up while the reading
// stays at or above the mark. The reading rises in steps of more than 1% of the limit to past the
// urgent share, and a command grows by 400 MiB: the guard reads no smaps on its loop, keeps nothing
// of the give-up, and ends nothing, until the reading has gone below the mark; at the next reading
// at the mark it ends the command.
func TestMemoryGuardThatIsNoIssuePodsActsAsBeforeAfterAGiveUp(t *testing.T) {
	pod := newFakePod(t)
	grower := stepCommand(300, 100*mib)
	pod.add(agent(3*gib), grower)
	pod.setLimit(strconv.FormatUint(stepLimit, 10))
	pod.setAnon(3500 * mib)
	h := newHarness(t, pod, protect("tester", 100))
	reads := recordReads(h)
	h.run()
	requireGaveUp(h, reasonNothingToEnd)
	atGiveUp := loopReads(reads())

	for i, reading := range []uint64{3540 * mib, 3600 * mib, 3700 * mib, 3900 * mib} {
		pod.resize(&grower, 100*mib+uint64(i+1)*100*mib)
		readAndTick(h, reading)
	}
	if got := loopReads(reads()) - atGiveUp; got != 0 || h.g.stop.table != nil || len(h.g.stop.sizes) != 0 {
		t.Fatalf("after the give-up the guard's loop read %d smaps and keeps the give-up's table %p and sizes %v, want none of them",
			got, h.g.stop.table, h.g.stop.sizes)
	}
	h.requireKilled()
	if stopped := h.log.with("stopped "); len(stopped) != 1 {
		t.Fatalf("the stopped lines are %q, want the give-up's alone", stopped)
	}

	readAndTick(h, 3390*mib)
	readAndTick(h, 3500*mib)
	h.requireKilled(300)
}
