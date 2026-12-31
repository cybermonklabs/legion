//go:build linux

package memoryguard

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// The live test (live_test.go) runs on demand alone, so these tests hold its judges to the lines
// and readings of a real guard: the guard runs on fixture /proc and cgroup files with a fake clock,
// and the live test's own watch takes its readings, kills and lines. A change to the lines the
// judges read, or to what they check, fails here in CI.

// liveFixture feeds a harness's guard to a guardWatch, as liveRun.startGuard does for a live run.
type liveFixture struct {
	h      *harness
	w      *guardWatch
	lines  int
	killed int
}

func watchHarness(h *harness, act int) *liveFixture {
	f := &liveFixture{h: h, w: &guardWatch{act: act, notify: make(chan struct{}, 1), keep: true, now: h.clock.Now}}
	h.g.observe = f.w.observe
	return f
}

// collect hands the watch what the guard wrote and sent since the last collect: its lines, then its
// kills, each of the reading the watch took last.
func (f *liveFixture) collect() {
	lines := f.h.log.all()
	for _, line := range lines[f.lines:] {
		f.w.line(line)
	}
	f.lines = len(lines)
	kills := f.h.killed()
	for _, k := range kills[f.killed:] {
		f.w.sink(k)
	}
	f.killed = len(kills)
}

func (f *liveFixture) read(anon uint64) {
	f.h.t.Helper()
	f.h.pod.setAnon(anon)
	f.h.tick()
	f.collect()
}

// liveRoles classifies every process of the fixture as the live test's own, and the guard's own
// process as spared, as liveRun.classify does.
func liveRoles(t *Table) map[int]Class {
	classes := map[int]Class{}
	for _, p := range t.Processes() {
		classes[p.PID] = Class{Role: liveRole, Protected: p.PID == fakeSelf}
	}
	return classes
}

func failedLiveChecks(checks []liveCheck) []string {
	var failed []string
	for _, c := range checks {
		if !c.ok {
			failed = append(failed, c.name)
		}
	}
	return failed
}

func requireLiveChecks(t *testing.T, what string, checks []liveCheck, wantFailed ...string) {
	t.Helper()
	if len(checks) == 0 {
		t.Fatalf("%s: the judge returned no check", what)
	}
	if got := failedLiveChecks(checks); !slices.Equal(got, wantFailed) {
		var all []string
		for _, c := range checks {
			all = append(all, fmt.Sprintf("%s=%t (%s)", c.name, c.ok, c.detail))
		}
		t.Fatalf("%s: the failed checks are %q, want %q; every check:\n%s", what, got, wantFailed, strings.Join(all, "\n"))
	}
}

// liveV2Fixture runs the v2-processes scenario on fixture files: the spared process, three
// holders, small processes and a grower, which the guard ends at its first reading at the mark.
func liveV2Fixture(t *testing.T) liveV2Run {
	t.Helper()
	pod := newFakePod(t)
	const spared = 512 * mib
	pod.addSelf(fakeProcess{args: []string{"memoryguard.test"}, anon: spared})
	v := liveV2Run{limit: podLimit, act: harnessStart.ActPercent, interval: harnessStart.Interval, self: fakeSelf, grower: 500,
		bytes: map[int]uint64{fakeSelf: spared}}
	for i, size := range []uint64{200 * mib, 400 * mib, 800 * mib} {
		pid := 300 + i
		pod.add(fakeProcess{pid: pid, ppid: 1, args: []string{"python3", "-c", "hold"}, anon: size})
		v.holders, v.bytes[pid] = append(v.holders, pid), size
	}
	for i := range 20 {
		pid := 400 + i
		pod.add(fakeProcess{pid: pid, ppid: 1, args: []string{"python3", "-c", "small"}, anon: liveSmallBytes})
		v.smalls, v.bytes[pid] = append(v.smalls, pid), liveSmallBytes
	}
	grower := fakeProcess{pid: v.grower, ppid: 1, args: []string{"memoryguard.test", "-test.run=^TestMemoryGuardLiveSandbox$"}, anon: liveGrowStep}
	pod.add(grower)
	v.live = 2 + len(v.holders) + len(v.smalls)
	pod.setAnon(2000 * mib)

	h := newHarness(t, pod, liveRoles)
	h.signal.onKill = exitFreeing(pod, 0)
	f := watchHarness(h, harnessStart.ActPercent)
	h.run()
	f.collect()
	for _, reading := range []uint64{2200, 3100, 3300, 3500} {
		pod.resize(&grower, grower.anon+liveGrowStep)
		f.read(reading * mib)
		// The grower reached its new size before the reading that first saw it.
		v.growth = append(v.growth, liveGrowth{at: f.w.readings[len(f.w.readings)-1].at, bytes: grower.anon})
	}
	h.requireKilled(v.grower)
	// The guard writes the kill's processes line at its reading after the kill.
	f.read(2800 * mib)
	v.readings, v.lines = f.w.kept()
	v.kill, _ = f.w.firstKill()
	return v
}

func TestTheLiveV2JudgePassesAGuardThatEndsTheGrowerAtTheMarkAndNamesItsProcesses(t *testing.T) {
	v := liveV2Fixture(t)
	requireLiveChecks(t, "the guard's own run", liveJudgeV2(v))
}

func TestTheLiveV2JudgeFailsAGrowerTheGuardDidNotEnd(t *testing.T) {
	v := liveV2Fixture(t)
	v.grower = 999
	requireLiveChecks(t, "a grower of pid 999, which no line names", liveJudgeV2(v), "first_kill_ended_grower", "band_names")
}

func TestTheLiveV2JudgeFailsARunWithNoProcessesLineAfterTheKill(t *testing.T) {
	v := liveV2Fixture(t)
	kept := slices.DeleteFunc(slices.Clone(v.lines), func(l liveGuardLine) bool {
		return strings.HasPrefix(l.text, liveProcessesPrefix+"trigger="+liveTriggerKill+" ")
	})
	if len(kept) != len(v.lines)-1 {
		t.Fatalf("the guard wrote %d processes lines of trigger=%s, want one; its lines:\n%s", len(v.lines)-len(kept), liveTriggerKill, liveLineTexts(v.lines))
	}
	v.lines = kept
	requireLiveChecks(t, "the run without its kill's processes line", liveJudgeV2(v), "kill_line", "kill_names")
}

func TestTheLiveV2JudgeFailsAProcessesLineItCannotRead(t *testing.T) {
	v := liveV2Fixture(t)
	i := slices.IndexFunc(v.lines, func(l liveGuardLine) bool {
		return strings.HasPrefix(l.text, liveProcessesPrefix+"trigger="+liveTriggerBand+" ")
	})
	if i < 0 {
		t.Fatalf("the guard wrote no processes line of trigger=%s; its lines:\n%s", liveTriggerBand, liveLineTexts(v.lines))
	}
	broken := v.lines[i]
	broken.text = strings.Replace(broken.text, " named=", " named=9", 1)
	v.lines = append(slices.Clone(v.lines), broken)
	requireLiveChecks(t, "a processes line whose named count is not its list's", liveJudgeV2(v), "processes_lines_read")
}

// liveV7Fixture runs the v7-after-stop scenario on fixture files: the guard gives the rise up with
// nothing to end, and then ends the command that grew 1% of the limit since, by the since-stop rule.
func liveV7Fixture(t *testing.T) liveV7Run {
	t.Helper()
	pod := newFakePod(t)
	grower := stepCommand(300, 100*mib)
	pod.add(agent(3*gib), grower)
	var f *liveFixture
	h := afterGiveUp(t, pod, protect("tester", 100), func(h *harness) { f = watchHarness(h, harnessStart.ActPercent) })
	f.collect()
	pod.resize(&grower, 100*mib+oneStep)
	f.read(3500*mib + oneStep)
	h.requireKilled(grower.pid)
	v := liveV7Run{limit: stepLimit, grower: grower.pid}
	v.readings, v.lines = f.w.kept()
	v.kill, _ = f.w.firstKill()
	return v
}

func TestTheLiveV7JudgePassesAGuardThatGivesUpAndThenEndsTheGrowerSinceTheStop(t *testing.T) {
	v := liveV7Fixture(t)
	requireLiveChecks(t, "the guard's own run", liveJudgeV7(v))
}

func TestTheLiveV7JudgeFailsAGrowerTheGuardDidNotEnd(t *testing.T) {
	v := liveV7Fixture(t)
	v.grower = 999
	requireLiveChecks(t, "a grower of pid 999, which no line names", liveJudgeV7(v), "since_stop_kill")
}

func TestTheLiveV7JudgeFailsARunWithNoGiveUp(t *testing.T) {
	v := liveV7Fixture(t)
	kept := slices.DeleteFunc(slices.Clone(v.lines), func(l liveGuardLine) bool { return liveIsStopped(l.text) })
	if len(kept) == len(v.lines) {
		t.Fatalf("the guard wrote no stopped line; its lines:\n%s", liveLineTexts(v.lines))
	}
	v.lines = kept
	requireLiveChecks(t, "the run without its stopped line", liveJudgeV7(v), "gave_up_nothing_to_end", "since_stop_reading")
}

func liveLineTexts(lines []liveGuardLine) string {
	texts := make([]string, len(lines))
	for i, l := range lines {
		texts[i] = fmt.Sprintf("reading %d at %s: %s", l.reading, l.at.Format(time.RFC3339Nano), l.text)
	}
	return strings.Join(texts, "\n")
}
