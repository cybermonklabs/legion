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

const stepLimit = 4000 * mib

const oneStep = stepLimit / 100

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

func stepCommand(pid int, anon uint64) fakeProcess {
	return fakeProcess{pid: pid, ppid: 100, args: []string{"python3", "work" + strconv.Itoa(pid) + ".py"}, anon: anon}
}

func garbleStat(pod *fakePod, pid int) {
	pod.t.Helper()
	pod.writeWhole(filepath.Join(pod.proc, strconv.Itoa(pid), "stat"), strconv.Itoa(pid)+" no command name\n")
}

func loopReads(reads []smapsReadAt) int {
	n := 0
	for _, r := range reads {
		if !r.scan {
			n++
		}
	}
	return n
}

func readAndTick(h *harness, anon uint64) {
	h.t.Helper()
	h.pod.setAnon(anon)
	h.tick()
}

func requireSinceStopKill(h *harness, i, pid int, size, reading uint64) {
	h.t.Helper()
	requireChosenKill(h, i, pid, "tester", size, reading, ruleSinceStop, shimwire.MemoryKillCauseGuard)
}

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

func TestMemoryGuardAfterAGiveUpGivesNoBaseToAProcessUnreadAtTheGiveUp(t *testing.T) {
	for _, tc := range []struct {
		name   string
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

func TestMemoryGuardAfterAGiveUpCountsAPidUsedAgainFromZero(t *testing.T) {
	for _, tc := range []struct {
		name   string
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

func TestMemoryGuardAfterAGiveUpGivesUpAgainWhereOnlySparedMemoryGrew(t *testing.T) {
	pod := newFakePod(t)
	spared := agent(3 * gib)
	pod.add(spared, stepCommand(300, 100*mib))
	var reads func() []smapsReadAt
	h := afterGiveUp(t, pod, protect("tester", 100), func(h *harness) { reads = recordReads(h) })
	firstStop := stamp(h.clock.Now())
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

func TestMemoryGuardAfterAGiveUpKeepsNoSizeOfAStepWhoseKillIsNotSent(t *testing.T) {
	pod := newFakePod(t)
	grown := stepCommand(301, 50*mib)
	pod.add(agent(3*gib), stepCommand(300, 150*mib), grown)
	h := afterGiveUp(t, pod, protect("tester", 100), func(h *harness) {
		h.signal.onOpen = func(pid int) {
			if pid == grown.pid {
				pod.remove(pid)
			}
		}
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
