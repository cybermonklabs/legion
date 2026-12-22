//go:build linux

package memoryguard

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// The tests of the pure parts of TestMemoryGuardLiveSandbox's built-in scenarios: its verdicts of
// v2 and v7, which run in a builds Job and not in CI. Each line here is written by the guard's own
// format (lines.go). This file names what main's package lacks, and so stays out of the negative
// controls, which copy live_test.go alone into main's package.

// liveFixtureLimit is the limit of the verdicts' fixtures: an 8 GiB pod's, as v2's and v7's Jobs.
const liveFixtureLimit = 8 << 30

// liveV2Fixture is v2 as the head's guard runs it at an 8 GiB limit, every line by the guard's own
// format: its started line at 75; a reading below the band, then the stay from the band's start up
// to the mark, at whose first reading the guard ends the grower; the band line of the stay's first
// reading, and, where secondBand is not 0, a second band line that far after it; and the kill's
// ended line and the kill's processes line, which the grower has left. Each line names the spared
// process, the three holders, the go command and, in the band lines, the grower, each of its size
// within 5% of what it said it holds, the holders and the small ones python3s about 5 MiB over their
// bytes (liveHolderScript), and sums the role over every process of the run, the hundred small ones
// in the rest.
func liveV2Fixture(secondBand time.Duration) liveV2Run {
	const limit = liveFixtureLimit
	start := time.Date(2026, 12, 3, 4, 0, 0, 0, time.UTC)
	mark, band := share(limit, 75), bandStart(limit, 75)
	stay := start.Add(200 * time.Millisecond)
	third := stay.Add(cmp.Or(secondBand, 100*time.Millisecond))
	atMark := third.Add(100 * time.Millisecond)
	readings := []liveReading{
		{at: start, reading: 3 << 30, limit: limit},
		{at: start.Add(100 * time.Millisecond), reading: band - 1, limit: limit},
		{at: stay, reading: band + 1, limit: limit},
		{at: third, reading: band + 400<<20, limit: limit},
		{at: atMark, reading: mark + 30<<20, limit: limit},
		{at: atMark.Add(100 * time.Millisecond), reading: 3 << 30, limit: limit},
	}
	v := liveV2Run{
		limit: limit, act: 75, interval: 100 * time.Millisecond, self: 100, holders: []int{201, 202, 203}, grower: 500,
		bytes: map[int]uint64{100: 1 << 30, 201: 200 << 20, 202: 400 << 20, 203: 800 << 20}, live: 2 + 3 + liveSmalls,
		readings: readings,
		growth: []liveGrowth{
			{at: start, bytes: 0}, {at: stay.Add(-50 * time.Millisecond), bytes: 2300 << 20}, {at: stay.Add(50 * time.Millisecond), bytes: 2364 << 20},
		},
	}
	for i := range liveSmalls {
		v.smalls = append(v.smalls, 300+i)
		v.bytes[300+i] = liveSmallBytes
	}
	scanned := func(grower bool) []scannedProcess {
		ps := []scannedProcess{
			{key: procKey{pid: 100}, class: Class{Role: liveRole, Protected: true}, size: 1<<30 + 30<<20, executable: "memoryguard.test"},
			{key: procKey{pid: 2}, size: 60 << 20, executable: "go"},
			{key: procKey{pid: 1}, size: 3 << 20, executable: "bash"},
		}
		for _, pid := range v.holders {
			ps = append(ps, scannedProcess{key: procKey{pid: pid}, class: Class{Role: liveRole}, size: v.bytes[pid] + 5<<20, executable: "python3.13"})
		}
		for _, pid := range v.smalls {
			ps = append(ps, scannedProcess{key: procKey{pid: pid}, class: Class{Role: liveRole}, size: 7 << 20, executable: "python3.13"})
		}
		if grower {
			ps = append(ps, scannedProcess{key: procKey{pid: v.grower}, class: Class{Role: liveRole}, size: 2330 << 20, executable: "memoryguard.test"})
		}
		rankScanned(ps)
		return ps
	}
	processes := func(trigger string, at int, grower bool) string {
		f := processesFieldsOf(scanned(grower))
		return fmt.Sprintf(processesLine, trigger, stamp(start), stamp(readings[at].at), readings[at].reading, uint64(limit),
			f.named, f.restCount, f.restBytes, 0, 0, f.noRole, f.roles, f.list)
	}
	v.lines = []liveGuardLine{
		{text: fmt.Sprintf(startedLine, 75, 10, 5*time.Second, 100*time.Millisecond, uint64(limit), readings[0].reading), reading: 0, at: start},
		{text: processes(triggerBand, 2, true), reading: 3, at: readings[3].at},
	}
	if secondBand != 0 {
		v.lines = append(v.lines, liveGuardLine{text: processes(triggerBand, 3, true), reading: 4, at: readings[4].at})
	}
	v.lines = append(v.lines,
		liveGuardLine{text: fmt.Sprintf(endedLine, v.grower, liveRole, uint64(2400<<20), readings[4].reading, uint64(7<<30), uint64(0), uint64(limit),
			ruleGrew, sizesReading, uint64(0), "-", warmUpNone, firstYes, "memoryguard.test"), reading: 4, at: atMark},
		liveGuardLine{text: processes(triggerKill, 4, false), reading: 5, at: readings[5].at},
	)
	v.kill = watchedKill{
		Kill:     Kill{LauncherMemoryKill: shimwire.LauncherMemoryKill{PID: v.grower, ReadingBytes: readings[4].reading, LimitBytes: limit}},
		decision: 12 * time.Millisecond, reading: 4,
	}
	return v
}

// liveFailed is the names of the checks that did not hold.
func liveFailed(checks []liveCheck) []string {
	var failed []string
	for _, c := range checks {
		if !c.ok {
			failed = append(failed, c.name)
		}
	}
	return failed
}

// v2's verdict passes a run as the head's guard writes it, and fails by name each part a run of
// main's package misses, which writes no processes line and kills at its own mark of 85%, while the
// parts it does meet pass.
func TestLiveV2VerdictPassesAHeadRunAndFailsEachPartAMainRunMisses(t *testing.T) {
	head := liveJudgeV2(liveV2Fixture(0))
	if failed := liveFailed(head); len(failed) != 0 {
		t.Errorf("v2's verdict of a head run failed %v, want none: %+v", failed, head)
	}
	main := liveV2Fixture(0)
	main.readings[4].reading = share(liveFixtureLimit, 85) + 20<<20
	main.kill.ReadingBytes = main.readings[4].reading
	main.lines = []liveGuardLine{
		{text: fmt.Sprintf(startedLine, 85, 10, 5*time.Second, 100*time.Millisecond, uint64(liveFixtureLimit), main.readings[0].reading), reading: 0},
		{text: fmt.Sprintf(endedLine, main.grower, liveRole, uint64(3000<<20), main.readings[4].reading, uint64(7<<30), uint64(0), uint64(liveFixtureLimit),
			ruleGrew, sizesReading, uint64(0), "-", warmUpNone, firstYes, "memoryguard.test"), reading: 4},
	}
	want := []string{"started_act_percent", "first_kill_reading", "band_first", "band_apart", "kill_line", "band_names", "kill_names", "sizes", "small_rest", "role_sums"}
	if failed := liveFailed(liveJudgeV2(main)); !slices.Equal(failed, want) {
		t.Errorf("v2's verdict of a main run failed %v, want %v", failed, want)
	}
}

// v2's verdict holds the band's scans to the guard's band starts: the stay's first band line at the
// stay's first reading, and each next one 10 s or more after the one before it, by the guard's own
// readings. A first band line at the stay's second reading, as one whose start found the slot busy,
// fails band_first alone, and one 9.9 s after the one before fails band_apart alone, where 10 s
// passes.
func TestLiveV2VerdictHoldsTheBandScansToTheStaysFirstReadingAndTenSecondsApart(t *testing.T) {
	late := liveV2Fixture(0)
	p, _, err := liveParseProcesses(late.lines[1].text)
	if err != nil {
		t.Fatal(err)
	}
	late.lines[1].text = strings.Replace(late.lines[1].text,
		fmt.Sprintf("at=%s reading=%d ", p.at.Format(time.RFC3339), p.reading),
		fmt.Sprintf("at=%s reading=%d ", stamp(late.readings[3].at), late.readings[3].reading), 1)
	if failed := liveFailed(liveJudgeV2(late)); !slices.Equal(failed, []string{"band_first"}) {
		t.Errorf("v2's verdict of a first band line at the stay's second reading failed %v, want [band_first]", failed)
	}
	for _, tc := range []struct {
		gap    time.Duration
		failed []string
	}{{9900 * time.Millisecond, []string{"band_apart"}}, {10 * time.Second, nil}} {
		if failed := liveFailed(liveJudgeV2(liveV2Fixture(tc.gap))); !slices.Equal(failed, tc.failed) {
			t.Errorf("v2's verdict of two band lines %s apart failed %v, want %v", tc.gap, failed, tc.failed)
		}
	}
}

// liveV7Fixture is v7 as the head's guard runs it at an 8 GiB limit, in MiB above base: the give-up
// with nothing to end at base, a dip of 10 MiB, which is the lowest since, and the grower's rises of
// 64 MiB a step; the guard ends the grower at the reading at index kill, by rule. Where again is
// set, the guard gives the rise up once more at the reading after the dip.
func liveV7Fixture(kill int, rule string, again bool) liveV7Run {
	const limit, base = liveFixtureLimit, 6400 << 20
	start := time.Date(2026, 12, 3, 4, 0, 0, 0, time.UTC)
	var readings []liveReading
	for i, mib := range []int{0, -10, 54, 118, 140} {
		readings = append(readings, liveReading{at: start.Add(time.Duration(i) * 100 * time.Millisecond), reading: uint64(base + mib<<20), limit: limit})
	}
	stopped := func(reason string, at int) liveGuardLine {
		return liveGuardLine{text: fmt.Sprintf(stoppedLine, reason, readings[at].reading, uint64(100<<20), uint64(6200<<20), uint64(0), uint64(0), uint64(limit), 0, "none"), reading: at}
	}
	v := liveV7Run{limit: limit, grower: 700, readings: readings}
	v.lines = []liveGuardLine{
		{text: fmt.Sprintf(startedLine, 75, 10, 5*time.Second, 100*time.Millisecond, uint64(limit), readings[0].reading), reading: 0},
		stopped(reasonNothingToEnd, 0),
	}
	if again {
		v.lines = append(v.lines, stopped(reasonNotFallen, 2))
	}
	v.lines = append(v.lines, liveGuardLine{text: fmt.Sprintf(endedLine, v.grower, liveRole, uint64(192<<20), readings[kill].reading, uint64(7<<30), uint64(0), uint64(limit),
		rule, sizesReading, uint64(0), "-", warmUpNone, firstYes, "memoryguard.test"), reading: kill})
	v.kill = watchedKill{Kill: Kill{LauncherMemoryKill: shimwire.LauncherMemoryKill{PID: v.grower, ReadingBytes: readings[kill].reading, LimitBytes: limit}}, reading: kill}
	return v
}

// v7's verdict holds the since-stop kill to 1% of the limit plus one interval's growth above the
// lowest reading since the last give-up before it: a kill 118 MiB above the base, 128 above the
// dip, passes, and one 150 MiB above the dip, past 1% (81.92 MiB) and the grower's 64 MiB, fails,
// unless the guard gave the rise up again after the dip, which starts the lowest again there. A kill
// of another rule fails since_stop_kill.
func TestLiveV7VerdictBoundsTheKillByTheLowestReadingSinceTheLastGiveUp(t *testing.T) {
	for _, tc := range []struct {
		name   string
		run    liveV7Run
		failed []string
	}{
		{"a kill 128 MiB above the lowest", liveV7Fixture(3, ruleSinceStop, false), nil},
		{"a kill 150 MiB above the lowest", liveV7Fixture(4, ruleSinceStop, false), []string{"since_stop_reading"}},
		{"a kill 86 MiB above the lowest since a second give-up", liveV7Fixture(4, ruleSinceStop, true), nil},
		{"a kill of the grew rule", liveV7Fixture(3, ruleGrew, false), []string{"since_stop_kill"}},
	} {
		if failed := liveFailed(liveJudgeV7(tc.run)); !slices.Equal(failed, tc.failed) {
			t.Errorf("%s: v7's verdict failed %v, want %v: %+v", tc.name, failed, tc.failed, liveJudgeV7(tc.run))
		}
	}
}

// A built-in scenario's verdict line names every check: each passed one where all passed, else
// each failed one with what it read, then the passed ones.
func TestLiveVerdictNamesEachFailedCheckAndThePassedOnes(t *testing.T) {
	pass, fail := liveVerdict([]liveCheck{{name: "a", ok: true, detail: "x"}, {name: "b", ok: true}})
	if pass != "checks=a,b" || fail != "" {
		t.Errorf("liveVerdict of two passed checks = %q, %q; want %q, %q", pass, fail, "checks=a,b", "")
	}
	pass, fail = liveVerdict([]liveCheck{{name: "a", ok: true}, {name: "b", detail: "read 1"}, {name: "c", detail: "read 2"}})
	if want := "failed checks: b (read 1); c (read 2); passed checks: a"; pass != "" || fail != want {
		t.Errorf("liveVerdict of a passed and two failed checks = %q, %q; want %q, %q", pass, fail, "", want)
	}
}
