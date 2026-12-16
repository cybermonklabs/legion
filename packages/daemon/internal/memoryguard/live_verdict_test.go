//go:build linux

package memoryguard

import (
	"cmp"
	"fmt"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/liveprogram"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// The tests of the pure parts of guardLiveProgram's built-in scenarios: its readers of the guard's
// lines and its verdicts of v2 and v7, which an operator's run of the program checks and CI does
// not, and the command the guide gives for it. Each line here is written by the guard's own format
// (lines.go), so a reader that drifts from the writer fails here. This file names what main's
// package lacks, and so stays out of the negative controls, which copy live_test.go alone into
// main's package.

// liveGuide is the issue-pod memory guard guide, whose "Measuring it again" gives the command an
// operator runs the guard's live program with. The test reads the guide itself and not a copy, so
// the command it holds is the one an operator copies.
const liveGuide = "../../../../docs/kubernetes/the-memory-guard-in-an-issue-pod.md"

// The guide's command for the guard's live program is one the program takes. Its binary is this
// package's test binary under the name //packages/daemon:memory_guard_live gives it, the program it
// names is one the binary holds (livePrograms), every variable it sets is one the program reads,
// and readLiveConfig, given those variables and no other of the program's, accepts them. A command
// that leaves out a variable its scenario needs exits 1 at that first check and measures nothing,
// and the guide is the one record of how the measurement runs.
func TestTheGuidesGuardCommandIsOneTheProgramTakes(t *testing.T) {
	text, err := os.ReadFile(liveGuide)
	if err != nil {
		t.Fatalf("read the guide: %v", err)
	}
	opens := "`env " + liveprogram.Env + "=guard "
	var commands []string
	for line := range strings.Lines(string(text)) {
		if _, after, found := strings.Cut(line, opens); found {
			span, _, closed := strings.Cut(after, "`")
			if !closed {
				t.Fatalf("%s: the code span that opens %s does not close on its line: %q", liveGuide, opens, line)
			}
			commands = append(commands, strings.TrimPrefix(opens, "`")+span)
		}
	}
	if len(commands) != 1 {
		t.Fatalf("%s gives %d commands that start %s, want one: %q", liveGuide, len(commands), strings.TrimPrefix(opens, "`"), commands)
	}
	fields := strings.Fields(commands[0])
	env, binary := map[string]string{}, ""
	for i, field := range fields[1:] {
		name, value, isVariable := strings.Cut(field, "=")
		if !isVariable {
			if i != len(fields)-2 {
				t.Fatalf("the guide's command %q gives arguments after the binary %s, which the program reads none of", commands[0], field)
			}
			binary = field
			break
		}
		env[name] = value
	}
	if path.Base(binary) != "memoryguard.test" {
		t.Errorf("the guide's command %q runs %q, want the memoryguard.test that //packages/daemon:memory_guard_live writes", commands[0], binary)
	}
	if _, held := livePrograms[env[liveprogram.Env]]; !held {
		t.Errorf("the guide's command %q names the program %q, which this binary does not hold", commands[0], env[liveprogram.Env])
	}
	read := []string{liveGuardEnv, liveSettingsEnv, liveRunEnv, liveExpectEnv, liveSecondsEnv, liveCPUSecondsEnv, liveScenarioEnv, liveSparedBytesEnv, liveIssuePodEnv}
	for name := range env {
		if name != liveprogram.Env && !slices.Contains(read, name) {
			t.Errorf("the guide's command %q sets %s, which the program does not read", commands[0], name)
		}
	}
	for _, name := range read {
		t.Setenv(name, env[name])
	}
	c, err := readLiveConfig()
	if err != nil {
		t.Fatalf("readLiveConfig refuses the guide's command %q: %v", commands[0], err)
	}
	if c.scenario != env[liveScenarioEnv] || c.guardOn != (env[liveGuardEnv] == "on") {
		t.Errorf("readLiveConfig read the guide's command %q as scenario %q with the guard on %t", commands[0], c.scenario, c.guardOn)
	}
}

// The guard's words live_test.go writes itself, so it builds in main's package, are the head's.
func TestLiveVerdictReadsTheGuardsOwnWords(t *testing.T) {
	if liveIssueActDefault != shimwire.MemoryGuardIssueActDefault || Defaults().ActPercent != liveIssueActDefault {
		t.Errorf("liveIssueActDefault is %d, want an issue pod's default act share %d, which Defaults gives as %d",
			liveIssueActDefault, shimwire.MemoryGuardIssueActDefault, Defaults().ActPercent)
	}
	for _, w := range []struct{ live, guard string }{
		{liveTriggerBand, triggerBand}, {liveTriggerKill, triggerKill}, {liveRuleSinceStop, ruleSinceStop},
	} {
		if w.live != w.guard {
			t.Errorf("the live program writes %q where the guard writes %q", w.live, w.guard)
		}
	}
	if liveBandEvery != bandScanEvery {
		t.Errorf("liveBandEvery is %s, want the guard's bandScanEvery %s", liveBandEvery, bandScanEvery)
	}
	if !strings.HasPrefix(processesLine, liveProcessesPrefix+"trigger=") {
		t.Errorf("the guard's processes line %q does not start with the live program's prefix %q", processesLine, liveProcessesPrefix)
	}
}

// liveName is an executable's name that holds each thing a reader of the processes line could take
// for a field of its own: quotes, a backslash, commas, spaces, `<`, and the names of the fields that
// follow the list's own.
const liveName = `a "quoted", spaced\name <b> no_role={} roles={"x":1} processes=[`

// The live program reads back a processes line the guard's own writer wrote, field by field, its JSON
// fields and a name that holds what they hold among them; any other line is no processes line, and
// one whose list is cut off reads as one that does not read.
func TestLiveParserReadsBackTheGuardsOwnProcessesLine(t *testing.T) {
	ps := []scannedProcess{
		{key: procKey{pid: 10, start: 1}, class: Class{Role: liveRole, Protected: true}, size: 1 << 30, executable: "memoryguard.test"},
		{key: procKey{pid: 11}, class: Class{Role: liveRole}, size: 800 << 20, executable: liveName},
		{key: procKey{pid: 12}, class: Class{Role: "none"}, size: 32 << 20, executable: "none-role"},
		{key: procKey{pid: 13}, size: 20 << 20, executable: "go"},
		{key: procKey{pid: 14}, class: Class{Role: liveRole}, size: 4 << 20, executable: "small"},
		{key: procKey{pid: 15}, size: 3 << 20, executable: "bash"},
	}
	rankScanned(ps)
	f := processesFieldsOf(ps)
	window := time.Date(2026, 12, 3, 4, 0, 0, 0, time.UTC)
	at := window.Add(17*time.Minute + 3*time.Second + 400*time.Millisecond)
	line := fmt.Sprintf(processesLine, triggerBand, stamp(window), stamp(at), uint64(5<<30), uint64(8<<30),
		f.named, f.restCount, f.restBytes, 2, 3, f.noRole, f.roles, f.list)
	got, ok, err := liveParseProcesses(line)
	if !ok || err != nil {
		t.Fatalf("liveParseProcesses(%q) = ok %t, %v; want the line read", line, ok, err)
	}
	if !got.at.Equal(at.Truncate(time.Second)) {
		t.Errorf("at = %s, want %s, the second the line writes", got.at, at.Truncate(time.Second))
	}
	got.at = time.Time{}
	role, none := liveRole, "none"
	want := liveProcessesLine{
		trigger: triggerBand, reading: 5 << 30, limit: 8 << 30, named: 4, restCount: 2, restBytes: 7 << 20, unread: 2, leftOut: 3,
		noRole: liveTotal{Count: 2, Bytes: 23 << 20},
		roles:  map[string]liveTotal{liveRole: {Count: 3, Bytes: 1<<30 + 804<<20}, "none": {Count: 1, Bytes: 32 << 20}},
		processes: []liveListed{
			{PID: 10, Role: &role, Size: 1 << 30, Executable: "memoryguard.test"},
			{PID: 11, Role: &role, Size: 800 << 20, Executable: liveName},
			{PID: 12, Role: &none, Size: 32 << 20, Executable: "none-role"},
			{PID: 13, Size: 20 << 20, Executable: "go"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("liveParseProcesses(%q) =\n%+v, want\n%+v", line, got, want)
	}
	started := fmt.Sprintf(startedLine, 75, 10, 5*time.Second, 100*time.Millisecond, uint64(8<<30), uint64(1<<30))
	if _, ok, err := liveParseProcesses(started); ok || err != nil {
		t.Errorf("liveParseProcesses(%q) = ok %t, %v; want no processes line", started, ok, err)
	}
	if _, ok, err := liveParseProcesses(line[:len(line)-10]); !ok || err == nil {
		t.Errorf("liveParseProcesses of a line whose list is cut off = ok %t, %v; want a processes line that does not read", ok, err)
	}
}

// The live program reads the guard's started, ended and stopped lines as the guard writes them, and a
// holder's lines as the holder writes them; an ended line's name that holds `rule=` and `pid=`
// changes nothing it reads.
func TestLiveParserReadsBackTheGuardsOwnStartedEndedAndStoppedLines(t *testing.T) {
	started := fmt.Sprintf(startedLine, 75, 10, 5*time.Second, 100*time.Millisecond, uint64(8<<30), uint64(1<<30))
	if act, ok := liveStartedAct(started); !ok || act != 75 {
		t.Errorf("liveStartedAct(%q) = %d, %t; want 75, true", started, act, ok)
	}
	settings := fmt.Sprintf(settingsLine, 75, 10, 5*time.Second, 100*time.Millisecond)
	if _, ok := liveStartedAct(settings); ok {
		t.Errorf("liveStartedAct(%q) read a settings line as the started line", settings)
	}
	ended := fmt.Sprintf(endedLine, 512, liveRole, uint64(300<<20), uint64(6<<30), uint64(7<<30), uint64(0), uint64(8<<30),
		ruleSinceStop, sizesReading, uint64(0), "-", `grow rule=grew pid=9 executable="x`)
	want := liveEnded{pid: 512, role: liveRole, rule: ruleSinceStop, size: 300 << 20, reading: 6 << 30}
	if got, ok := liveParseEnded(ended); !ok || got != want {
		t.Errorf("liveParseEnded(%q) = %+v, %t; want %+v, true", ended, got, ok, want)
	}
	if _, ok := liveParseEnded(started); ok {
		t.Errorf("liveParseEnded(%q) read the started line as an ended line", started)
	}
	for _, tc := range []struct {
		reason       string
		nothingToEnd bool
	}{{reasonNothingToEnd, true}, {reasonNotFallen, false}} {
		stopped := fmt.Sprintf(stoppedLine, tc.reason, uint64(6<<30), uint64(100<<20), uint64(5<<30), uint64(0), uint64(0), uint64(8<<30), 0, "none")
		if !liveIsStopped(stopped) || liveStoppedNothingToEnd(stopped) != tc.nothingToEnd {
			t.Errorf("of %q liveIsStopped = %t and liveStoppedNothingToEnd = %t; want true and %t",
				stopped, liveIsStopped(stopped), liveStoppedNothingToEnd(stopped), tc.nothingToEnd)
		}
	}
	if liveIsStopped(ended) {
		t.Errorf("liveIsStopped(%q) read an ended line as a stopped line", ended)
	}
	for _, tc := range []struct {
		line      string
		n         uint64
		first, ok bool
	}{
		{"held bytes=2097152", 2 << 20, true, true},
		{"grew bytes=67108864", 64 << 20, false, true},
		{"holder: hold 2097152 bytes: cannot allocate memory", 0, false, false},
	} {
		if n, first, ok := liveHeldBytes(tc.line); n != tc.n || first != tc.first || ok != tc.ok {
			t.Errorf("liveHeldBytes(%q) = %d, %t, %t; want %d, %t, %t", tc.line, n, first, ok, tc.n, tc.first, tc.ok)
		}
	}
}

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
			ruleGrew, sizesReading, uint64(0), "-", "memoryguard.test"), reading: 4, at: atMark},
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
			ruleGrew, sizesReading, uint64(0), "-", "memoryguard.test"), reading: 4},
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
		rule, sizesReading, uint64(0), "-", "memoryguard.test"), reading: kill})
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

// liveSetBool sets the guard's Config.IssuePod by its name at the head, and sets nothing on a struct
// without such a field, as main's Config is.
func TestLiveSetBoolSetsTheFieldWhereTheStructHasOne(t *testing.T) {
	var cfg Config
	if !liveSetBool(&cfg, "IssuePod", true) || !cfg.IssuePod {
		t.Errorf("liveSetBool(&Config{}, IssuePod, true) left IssuePod %t, want true", cfg.IssuePod)
	}
	mainConfig := struct{ Start Settings }{}
	if liveSetBool(&mainConfig, "IssuePod", true) {
		t.Error("liveSetBool set IssuePod on a struct that has no such field")
	}
}
