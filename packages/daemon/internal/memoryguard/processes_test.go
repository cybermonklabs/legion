package memoryguard

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The tests of the guard's processes line, written after each scan of every process the pod
// shows, at each hour scan, at the first reading of each stay at or above the band's start and
// then at most once in each 10 seconds, at the first kill of each rise, and with each stopped line
// it writes. Each reads the line back with encoding/json (parseProcessesLine).

// newIssueHarness is newHarnessWith for an issue pod's guard (IssuePod) at harnessStart, as the
// tests of the processes line run it: the fake pod's readings sit around harnessStart's 85% of
// podLimit.
func newIssueHarness(t *testing.T, pod *fakePod, classify Classifier) *harness {
	t.Helper()
	return newHarnessWith(t, pod, classify, Config{Start: harnessStart, IssuePod: true})
}

// roleSum is a role's total in a processes line, or no role's: how many processes, and their sizes'
// sum.
type roleSum struct {
	Count int    `json:"count"`
	Bytes uint64 `json:"bytes"`
}

// namedProcess is one entry of a processes line's list, its Role nil where the line gives JSON null,
// and its CPUMilliseconds too.
type namedProcess struct {
	PID             int     `json:"pid"`
	Role            *string `json:"role"`
	Size            uint64  `json:"size"`
	CPUMilliseconds *uint64 `json:"cpu_ms"`
	Executable      string  `json:"executable"`
}

// String is p as the tests compare it: its role `null` where the line gives none, and quoted where
// it gives one, so a role named none and no role read apart. It leaves the CPU time out, which
// cpuOf gives.
func (p namedProcess) String() string {
	role := "null"
	if p.Role != nil {
		role = strconv.Quote(*p.Role)
	}
	return fmt.Sprintf("pid=%d role=%s size=%d executable=%q", p.PID, role, p.Size, p.Executable)
}

// listed is the entry of pid, of role ("" for no role), size and executable, as String gives it.
func listed(pid int, role string, size uint64, executable string) string {
	p := namedProcess{PID: pid, Size: size, Executable: executable}
	if role != "" {
		p.Role = &role
	}
	return p.String()
}

// cpuOf is p's pid and CPU time as the CPU tests compare them: `<pid>:<cpu_ms>`, and `<pid>:null`
// where the line gives null.
func cpuOf(p namedProcess) string {
	if p.CPUMilliseconds == nil {
		return fmt.Sprintf("%d:null", p.PID)
	}
	return fmt.Sprintf("%d:%d", p.PID, *p.CPUMilliseconds)
}

// setCPU writes utime and stime, the fields 14 and 15 of pid's stat, as the words given, in place
// of the fixture's 5 and 3 (statLine).
func (p *fakePod) setCPU(pid int, utime, stime string) {
	p.t.Helper()
	path := filepath.Join(p.proc, strconv.Itoa(pid), "stat")
	stat, err := os.ReadFile(path)
	if err != nil {
		p.t.Fatal(err)
	}
	end := strings.LastIndexByte(string(stat), ')')
	fields := strings.Fields(string(stat[end+1:]))
	// The fields after the name's closing parenthesis start at field 3.
	fields[14-3], fields[15-3] = utime, stime
	p.writeWhole(path, string(stat[:end+1])+" "+strings.Join(fields, " ")+"\n")
}

// processesRead is one processes line read back (parseProcessesLine): line is the whole line.
type processesRead struct {
	line             string
	trigger          string
	window, at       string
	reading, limit   uint64
	named, restCount int
	restBytes        uint64
	unread, leftOut  int
	noRole           roleSum
	roles            map[string]roleSum
	processes        []namedProcess
}

// entries are the list of l as String gives each.
func (l processesRead) entries() []string {
	out := make([]string, len(l.processes))
	for i, p := range l.processes {
		out[i] = p.String()
	}
	return out
}

// processesKeys are the key=value fields of a processes line before its JSON ones, in their order.
var processesKeys = []string{"trigger", "window", "at", "reading", "limit", "named", "rest_count", "rest_bytes", "unread", "left_out"}

// parseProcessesLine reads line, a processes line after prefix (linePrefix for the guard's), back:
// its key=value fields in their order, its times as RFC 3339, and no_role, roles and processes each
// as one JSON value by encoding/json, strictly, the list last and each of its entries with the keys
// pid, role, size, cpu_ms and executable and no other. It fails the test on a line of any other
// shape.
func parseProcessesLine(t *testing.T, prefix, line string) processesRead {
	t.Helper()
	body, ok := strings.CutPrefix(line, prefix+"processes ")
	if !ok {
		t.Fatalf("%q is no processes line after %q", line, prefix)
	}
	head, tail, ok := strings.Cut(body, " no_role=")
	if !ok {
		t.Fatalf("the processes line %q has no no_role field", line)
	}
	fields := strings.Split(head, " ")
	if len(fields) != len(processesKeys) {
		t.Fatalf("the processes line %q has the fields %q before no_role, want %q", line, fields, processesKeys)
	}
	values := map[string]string{}
	for i, field := range fields {
		key, value, ok := strings.Cut(field, "=")
		if !ok || key != processesKeys[i] {
			t.Fatalf("field %d of the processes line %q is %q, want %s=", i, line, field, processesKeys[i])
		}
		values[key] = value
	}
	number := func(key string) uint64 {
		t.Helper()
		n, err := strconv.ParseUint(values[key], 10, 64)
		if err != nil {
			t.Fatalf("the processes line %q: %s: %v", line, key, err)
		}
		return n
	}
	for _, key := range []string{"window", "at"} {
		if _, err := time.Parse(time.RFC3339, values[key]); err != nil {
			t.Fatalf("the processes line %q: %s: %v", line, key, err)
		}
	}
	r := processesRead{
		line: line, trigger: values["trigger"], window: values["window"], at: values["at"],
		reading: number("reading"), limit: number("limit"), named: int(number("named")),
		restCount: int(number("rest_count")), restBytes: number("rest_bytes"),
		unread: int(number("unread")), leftOut: int(number("left_out")),
	}
	rest := cutJSON(t, line, tail, &r.noRole)
	rest = cutJSON(t, line, cutField(t, line, rest, "roles"), &r.roles)
	var list []json.RawMessage
	rest = cutJSON(t, line, cutField(t, line, rest, "processes"), &list)
	if rest != "" {
		t.Fatalf("the processes line %q goes on past its list: %q", line, rest)
	}
	if r.roles == nil || list == nil {
		t.Fatalf("the processes line %q gives null for roles or processes, want an object and an array", line)
	}
	r.processes = make([]namedProcess, len(list))
	for i, raw := range list {
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(raw, &keys); err != nil || len(keys) != 5 {
			t.Fatalf("entry %d of the processes line %q is %s, want an object of five keys", i, line, raw)
		}
		for _, key := range []string{"pid", "role", "size", "cpu_ms", "executable"} {
			if _, ok := keys[key]; !ok {
				t.Fatalf("entry %d of the processes line %q is %s, with no %s", i, line, raw, key)
			}
		}
		if rest := cutJSON(t, line, string(raw), &r.processes[i]); rest != "" {
			t.Fatalf("entry %d of the processes line %q is %s", i, line, raw)
		}
	}
	return r
}

// cutField is s past its leading ` key=`, failing the test where s does not start with it.
func cutField(t *testing.T, line, s, key string) string {
	t.Helper()
	rest, ok := strings.CutPrefix(s, " "+key+"=")
	if !ok {
		t.Fatalf("the processes line %q has no %s field where it is due: %q", line, key, s)
	}
	return rest
}

// cutJSON decodes the one JSON value s starts with into v, with no field v does not have, and answers
// what follows that value.
func cutJSON(t *testing.T, line, s string, v any) string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("the processes line %q: %v in %q", line, err, s)
	}
	return s[dec.InputOffset():]
}

// processesLines are the guard's processes lines in h's log, in order, read back.
func processesLines(t *testing.T, h *harness) []processesRead {
	t.Helper()
	var out []processesRead
	for _, line := range h.log.with("processes ") {
		out = append(out, parseProcessesLine(t, linePrefix, line))
	}
	return out
}

// withTrigger are the lines of ls whose trigger is trigger, in order.
func withTrigger(ls []processesRead, trigger string) []processesRead {
	return slices.DeleteFunc(slices.Clone(ls), func(l processesRead) bool { return l.trigger != trigger })
}

// atsOf are the at of each of ls, in order.
func atsOf(ls []processesRead) []string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = l.at
	}
	return out
}

// logIndex is the index of the first line of h's log that starts with linePrefix+what, -1 where none
// does.
func logIndex(h *harness, what string) int {
	return slices.IndexFunc(h.log.all(), func(line string) bool { return strings.HasPrefix(line, linePrefix+what) })
}

// scanHold holds one scan of a guard's at its first smaps read (scanSmapsRead): the first scan to
// read a smaps once the test has armed the hold waits there until the test lets it go, so the scan
// slot stays busy for as many readings as the test takes. holdScan sets it on the guard, before the
// guard runs.
type scanHold struct {
	armed   atomic.Bool
	held    chan struct{}
	release chan struct{}
	// let lets the held scan go; it is safe to call more than once and from any goroutine.
	let func()
}

func holdScan(h *harness) *scanHold {
	s := &scanHold{held: make(chan struct{}), release: make(chan struct{})}
	s.let = sync.OnceFunc(func() { close(s.release) })
	h.g.scanSmapsRead = func(int) {
		if s.armed.CompareAndSwap(true, false) {
			close(s.held)
			<-s.release
		}
	}
	return s
}

// arm holds the next scan the guard starts, and has h stop waiting for the guard's scans after each
// reading (scansHeld) until free. It is called once the guard runs: a test that fails while the scan
// is held lets it go at its cleanup, which then runs before the harness stops the guard.
func (s *scanHold) arm(h *harness) {
	h.t.Cleanup(s.let)
	h.scansHeld = true
	s.armed.Store(true)
}

// reached waits until the held scan has reached its first smaps read.
func (s *scanHold) reached(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the held scan's first smaps read", s.held)
}

// free lets the held scan go, waits for it to end, and has h wait for the guard's scans again.
func (s *scanHold) free(h *harness) {
	s.let()
	testwait.Returns(h.t, "the held scan, and any other, to end", h.g.scans.Wait)
	h.scansHeld = false
}

// quietStay is a pod whose agent, pid 100, holds 2 GiB beside pid 300 of anon bytes, under an issue
// pod's guard whose first reading, 4000 MiB, came while it was off, its second, 2000 MiB, below the
// band's start, and which is on again. That first reading is the hour's high, so no later reading
// of the hour starts an hour scan, and the guard's next reading at or above the band's start is a
// new stay's first, whose band scan starts while no other scan runs. The first reading's band
// scan has its line, written at the second, with the hour's start it left out. before has the
// harness set up before the guard runs; the hold holds a later scan.
func quietStay(t *testing.T, anon uint64, before func(h *harness)) (*fakePod, *harness, *scanHold, *fakeProcess) {
	t.Helper()
	pod := newFakePod(t)
	other := &fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: anon}
	pod.add(agent(2*gib), *other)
	pod.setAnon(4000 * mib)
	h := newIssueHarness(t, pod, protect("tester", 100))
	hold := holdScan(h)
	if before != nil {
		before(h)
	}
	h.g.Apply("tester", nil, false)
	h.run()
	pod.setAnon(2000 * mib)
	h.tick()
	h.g.Apply("tester", harnessWire, false)
	if got := processesLines(t, h); len(got) != 1 || got[0].trigger != "band" || got[0].leftOut != 1 {
		t.Fatalf("the quiet stay's first two readings wrote the processes lines %+v, want one band line with left_out=1", got)
	}
	return pod, h, hold, other
}

// The guard writes a processes line after each hour scan, as it writes the line of every scan, at
// the reading after the scan ends, with the reading the scan started at. In one hour two highs each
// start a scan, the agent the largest at the first and python, grown to 1500 MiB, at the second:
// two lines of trigger hour, each naming first the largest its scan read, and the hour line names
// the second's first process, the last line of the hour's hour scans before it.
func TestMemoryGuardWritesAProcessesLineAfterEachHourScanAndTheHourLineNamesTheLastOnesFirst(t *testing.T) {
	pod := newFakePod(t)
	python := fakeProcess{pid: 200, ppid: 100, args: []string{"python3", "-c", "work()"}, anon: 500 * mib}
	pod.add(agent(gib), python)
	pod.setAnon(2000 * mib)
	h := newIssueHarness(t, pod, protect("tester", 100)).run()
	firstAt := stamp(h.clock.Now())

	pod.resize(&python, 1500*mib)
	pod.setAnon(3000 * mib)
	h.tickAfter(10 * time.Minute)
	secondAt := stamp(h.clock.Now())
	pod.setAnon(1200 * mib)
	h.tickAfter(10 * time.Minute)
	// The next hour's first reading, which closes the first hour.
	h.tickAfter(45 * time.Minute)

	hourScans := withTrigger(processesLines(t, h), "hour")
	if len(hourScans) != 2 {
		t.Fatalf("the hour's processes lines are %+v, want two; the log:\n%s", hourScans, strings.Join(h.log.all(), "\n"))
	}
	for i, want := range []struct {
		at      string
		reading uint64
		first   string
	}{
		{firstAt, 2000 * mib, listed(100, "tester", gib, "omp")},
		{secondAt, 3000 * mib, listed(200, "tester", 1500*mib, "python3")},
	} {
		got := hourScans[i]
		if got.window != stamp(testStart) || got.at != want.at || got.reading != want.reading || got.limit != podLimit ||
			len(got.processes) == 0 || got.processes[0].String() != want.first {
			t.Fatalf("hour scan %d's line is %q, want window=%s at=%s reading=%d limit=%d and %s first", i, got.line,
				stamp(testStart), want.at, want.reading, podLimit, want.first)
		}
	}
	hours := h.log.with("hour ")
	largest := fmt.Sprintf(` largest_pid=200 largest_role=tester largest_size=%d largest_executable="python3"`, 1500*mib)
	if len(hours) != 1 || !strings.HasSuffix(hours[0], largest) {
		t.Fatalf("the hour lines are %q, want one ending %q", hours, largest)
	}
	// The hour line's processes line is the last before it of its window's hour scans.
	all := h.log.all()
	last := -1
	for i, line := range all[:slices.Index(all, hours[0])] {
		if strings.HasPrefix(line, linePrefix+"processes trigger=hour window="+stamp(testStart)+" ") {
			last = i
		}
	}
	if last < 0 || all[last] != hourScans[1].line {
		t.Fatalf("the last hour scan's line of the window before the hour line is not the second scan's; the log:\n%s", strings.Join(all, "\n"))
	}
}

// An hour scan that ends after its hour is over has its line with its own window, the hour it
// started in, and is credited to no hour. The test holds the scan the hour's second high starts
// until the next hour has begun, whose first reading finds the slot busy, and lets it end there: its
// line names python, grown while it was held, and counts that left-out start; the hour line of its
// own hour names the agent, from the hour's first scan, and the next hour's names no process.
func TestMemoryGuardWritesAnHourScanThatEndsAfterItsWindowWithItsOwnWindow(t *testing.T) {
	pod := newFakePod(t)
	python := fakeProcess{pid: 200, ppid: 100, args: []string{"python3", "work.py"}, anon: 500 * mib}
	pod.add(agent(gib), python)
	pod.setAnon(2000 * mib)
	h := newIssueHarness(t, pod, protect("tester", 100))
	hold := holdScan(h)
	h.run()
	hold.arm(h)
	pod.setAnon(3000 * mib)
	h.tickAfter(10 * time.Minute)
	heldAt := stamp(h.clock.Now())
	hold.reached(t)
	pod.resize(&python, 1500*mib)

	pod.setAnon(2500 * mib)
	h.tickAfter(55 * time.Minute)
	next := testStart.Add(time.Hour)
	if now := h.clock.Now(); now.Before(next) || !now.Before(next.Add(time.Hour)) {
		t.Fatalf("the reading at %s is not in the next hour", now)
	}
	hold.free(h)
	// Below the hour's high: the reading starts no scan, and takes the held one.
	pod.setAnon(2400 * mib)
	h.tick()
	h.tickAfter(time.Hour)

	var held []processesRead
	for _, l := range processesLines(t, h) {
		if l.at == heldAt {
			held = append(held, l)
		}
	}
	if len(held) != 1 || held[0].trigger != "hour" || held[0].window != stamp(testStart) || held[0].leftOut != 1 ||
		len(held[0].processes) == 0 || held[0].processes[0].String() != listed(200, "tester", 1500*mib, "python3") {
		t.Fatalf("the held scan's lines are %+v, want one of trigger hour and window %s naming python first, left_out=1; the log:\n%s",
			held, stamp(testStart), strings.Join(h.log.all(), "\n"))
	}
	hours := h.log.with("hour ")
	wants := []struct{ start, largest string }{
		{stamp(testStart), fmt.Sprintf(` largest_pid=100 largest_role=tester largest_size=%d largest_executable="omp"`, gib)},
		{stamp(next), ` largest_pid=0 largest_role=none largest_size=0 largest_executable=""`},
	}
	if len(hours) != len(wants) {
		t.Fatalf("the hour lines are %q, want two", hours)
	}
	for i, want := range wants {
		if !strings.HasPrefix(hours[i], linePrefix+"hour start="+want.start+" ") || !strings.HasSuffix(hours[i], want.largest) {
			t.Fatalf("hour line %d is %q, want the hour from %s ending %q", i, hours[i], want.start, want.largest)
		}
	}
}

// An hour in which no hour scan finished has its hour line, which names no process, and after it one
// processes line of trigger hour that names none either, with the hour's left_out: the test holds a
// scan of the hour before across the whole of the next hour, whose first reading finds the slot
// busy. That line gives the hour's high as its reading, at its time.
func TestMemoryGuardWritesAnEmptyProcessesLineAfterAnHourWithNoFinishedScan(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(gib), fakeProcess{pid: 200, ppid: 100, args: []string{"python3", "work.py"}, anon: 500 * mib})
	pod.setAnon(2000 * mib)
	h := newIssueHarness(t, pod, protect("tester", 100))
	hold := holdScan(h)
	h.run()
	hold.arm(h)
	pod.setAnon(3000 * mib)
	h.tickAfter(10 * time.Minute)
	hold.reached(t)

	pod.setAnon(2500 * mib)
	h.tickAfter(55 * time.Minute)
	highAt := stamp(h.clock.Now())
	pod.setAnon(2400 * mib)
	h.tickAfter(time.Hour)
	next := testStart.Add(time.Hour)

	hours := h.log.with("hour ")
	if len(hours) != 2 || !strings.HasPrefix(hours[1], linePrefix+"hour start="+stamp(next)+" ") ||
		!strings.HasSuffix(hours[1], ` largest_pid=0 largest_role=none largest_size=0 largest_executable=""`) {
		t.Fatalf("the hour lines are %q, want a second for the hour from %s naming no process", hours, stamp(next))
	}
	all := h.log.all()
	at := slices.Index(all, hours[1])
	if at+1 >= len(all) || !strings.HasPrefix(all[at+1], linePrefix+"processes ") {
		t.Fatalf("no processes line follows the hour line %q; the log:\n%s", hours[1], strings.Join(all, "\n"))
	}
	got := parseProcessesLine(t, linePrefix, all[at+1])
	if got.trigger != "hour" || got.window != stamp(next) || got.at != highAt || got.reading != 2500*mib || got.limit != podLimit ||
		got.named != 0 || got.restCount != 0 || got.restBytes != 0 || got.unread != 0 || got.leftOut != 1 ||
		got.noRole != (roleSum{}) || len(got.roles) != 0 || len(got.processes) != 0 {
		t.Fatalf("the line after the hour line is %q, want trigger=hour window=%s at=%s reading=%d naming no process, its roles empty and left_out=1",
			got.line, stamp(next), highAt, 2500*mib)
	}
	hold.free(h)
}

// A scan in which no process holds 16 MiB names its largest alone: the hour line and the processes
// line of trigger hour come from the one scan, the list names that 12 MiB process first and alone,
// and the rest's count and bytes hold the two others.
func TestMemoryGuardProcessesLineWithNothingOf16MiBNamesTheLargestAlone(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		fakeProcess{pid: 200, ppid: 1, args: []string{"python3", "a.py"}, anon: 12 * mib},
		fakeProcess{pid: 201, ppid: 1, args: []string{"node", "b.js"}, anon: 8 * mib},
		fakeProcess{pid: 202, ppid: 1, args: []string{"sleep", "600"}, anon: 5 * mib},
	)
	pod.setAnon(1000 * mib)
	h := newIssueHarness(t, pod, protect("tester")).run()
	h.tickAfter(time.Hour)

	lines := processesLines(t, h)
	if len(lines) != 1 {
		t.Fatalf("the processes lines are %+v, want the hour scan's alone", lines)
	}
	got := lines[0]
	if want := []string{listed(200, "tester", 12*mib, "python3")}; got.trigger != "hour" || got.at != stamp(testStart) ||
		got.named != 1 || !slices.Equal(got.entries(), want) || got.restCount != 2 || got.restBytes != 13*mib || got.unread != 0 ||
		got.noRole != (roleSum{}) || len(got.roles) != 1 || got.roles["tester"] != (roleSum{Count: 3, Bytes: 25 * mib}) {
		t.Fatalf("the processes line is %q, want the hour scan's naming %q alone, the two others in the rest", got.line, want)
	}
	hours := h.log.with("hour ")
	largest := fmt.Sprintf(` largest_pid=200 largest_role=tester largest_size=%d largest_executable="python3"`, 12*mib)
	if len(hours) != 1 || !strings.HasSuffix(hours[0], largest) || logIndex(h, "processes ") > logIndex(h, "hour ") {
		t.Fatalf("the hour lines are %q, want one ending %q after its processes line", hours, largest)
	}
}

// The band's scan starts at the first reading of a stay at or above the band's start, which at
// harnessStart's act share of 85 is 9 bytes under 3072 MiB: the reading of 3071 MiB before it is
// below it and starts none.
func TestMemoryGuardScansAtTheStaysFirstReadingInTheBand(t *testing.T) {
	if start := bandStart(podLimit, harnessStart.ActPercent); start <= 3071*mib || start > 3072*mib {
		t.Fatalf("the band starts at %d, not between 3071 and 3072 MiB", start)
	}
	pod := newFakePod(t)
	pod.add(agent(2*gib), fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "work.py"}, anon: 600 * mib})
	pod.setAnon(2000 * mib)
	h := newIssueHarness(t, pod, protect("tester", 100)).run()
	pod.setAnon(3071 * mib)
	h.tick()
	pod.setAnon(3072 * mib)
	h.tick()
	firstAt := stamp(h.clock.Now())
	h.tick()

	band := withTrigger(processesLines(t, h), "band")
	want := []string{listed(100, "tester", 2*gib, "omp"), listed(300, "tester", 600*mib, "python3")}
	if len(band) != 1 || band[0].at != firstAt || band[0].reading != 3072*mib || band[0].limit != podLimit ||
		band[0].window != stamp(testStart) || !slices.Equal(band[0].entries(), want) || band[0].leftOut != 0 {
		t.Fatalf("the band's lines are %+v, want one at %s of the reading %d naming %q", band, firstAt, 3072*mib, want)
	}
}

// While the reading stays at or above the band's start the band's scan starts at most once in each
// 10 seconds by the guard's clock: 25 seconds of readings 100 ms apart in the band give three band
// lines, at the stay's first reading and 10 and 20 seconds after it.
func TestMemoryGuardScansTheBandAtMostOnceInTenSeconds(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(2*gib), fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "work.py"}, anon: 600 * mib})
	pod.setAnon(2000 * mib)
	h := newIssueHarness(t, pod, protect("tester", 100)).run()
	pod.setAnon(3200 * mib)
	h.tick()
	first := h.clock.Now()
	for h.clock.Now().Sub(first) < 25*time.Second {
		h.tick()
	}
	want := []string{stamp(first), stamp(first.Add(10 * time.Second)), stamp(first.Add(20 * time.Second))}
	if got := atsOf(withTrigger(processesLines(t, h), "band")); !slices.Equal(got, want) {
		t.Fatalf("the band's lines are at %q, want %q", got, want)
	}
}

// A dip below the mark inside the band ends a rise and not the stay, so the band's scan does not
// start again there; a reading below the band's start ends the stay, and the next stay's first
// reading starts it again, within 10 seconds of the last.
func TestMemoryGuardScansAgainAtANewStayButNotAfterADipBelowTheMarkInTheBand(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(2*gib), fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 600 * mib})
	pod.setAnon(2000 * mib)
	h := newIssueHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	pod.setAnon(3200 * mib)
	h.tick()
	stay := stamp(h.clock.Now())
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300)
	// The dip, below the mark and in the band: the rise is over, the stay is not.
	pod.setAnon(3300 * mib)
	h.tickAfter(time.Second)
	dip := stamp(h.clock.Now())
	h.tick()
	pod.setAnon(2000 * mib)
	h.tickAfter(time.Second)
	pod.setAnon(3200 * mib)
	h.tickAfter(time.Second)
	next := stamp(h.clock.Now())
	h.tick()
	if spent := h.clock.Now().Sub(testStart); spent >= 10*time.Second {
		t.Fatalf("the stays took %s, not within 10 seconds", spent)
	}
	if got, want := atsOf(withTrigger(processesLines(t, h), "band")), []string{stay, next}; !slices.Equal(got, want) || dip == stay {
		t.Fatalf("the band's lines are at %q, want %q: none at the dip at %s", got, want, dip)
	}
	if kills := withTrigger(processesLines(t, h), "kill"); len(kills) != 1 {
		t.Fatalf("the kill's lines are %+v, want one", kills)
	}
}

// The first kill of a rise starts a scan once its lines are written, and no later kill of the rise
// does, nor each kill of an urgent reading beside the first: at the urgent reading at the mark the
// guard ends pids 302, 301 and 300, which grew over the window, and one kill line follows; at the
// next reading, fallen and still at the mark, it ends pid 303, the next kill of the rise, and starts
// no scan. The next rise's first kill, of pid 304, starts one.
func TestMemoryGuardScansAfterTheFirstKillOfARiseAndNotForTheRest(t *testing.T) {
	pod := newFakePod(t)
	growers := []*fakeProcess{
		{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 200 * mib},
		{pid: 301, ppid: 100, args: []string{"python3", "grow.py"}, anon: 300 * mib},
		{pid: 302, ppid: 100, args: []string{"python3", "grow.py"}, anon: 400 * mib},
	}
	pod.add(agent(2*gib), *growers[0], *growers[1], *growers[2], fakeProcess{pid: 303, ppid: 100, args: []string{"python3", "idle.py"}, anon: 700 * mib})
	pod.setAnon(3100 * mib)
	h := newIssueHarness(t, pod, protect("tester", 100))
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	grow := func() {
		for i, g := range growers {
			pod.resize(g, g.anon+uint64(i+1)*20*mib)
		}
	}
	for _, reading := range []uint64{3200, 3300, 3400} {
		grow()
		pod.setAnon(reading * mib)
		h.tick()
	}
	grow()
	pod.setAnon(3800 * mib)
	h.tick()
	h.requireKilled(302, 301, 300)
	pod.setAnon(3600 * mib)
	h.tick()
	h.requireKilled(302, 301, 300, 303)

	pod.setAnon(2000 * mib)
	h.tick()
	pod.add(fakeProcess{pid: 304, ppid: 100, args: []string{"python3", "next.py"}, anon: 600 * mib})
	pod.setAnon(3200 * mib)
	h.tick()
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(302, 301, 300, 303, 304)
	h.tick()

	var readings []uint64
	for _, l := range withTrigger(processesLines(t, h), "kill") {
		readings = append(readings, l.reading)
	}
	if want := []uint64{3800 * mib, 3500 * mib}; !slices.Equal(readings, want) {
		t.Fatalf("the kill lines are of the readings %v, want %v: one for each rise's first kill; the log:\n%s", readings, want, strings.Join(h.log.all(), "\n"))
	}
}

// A first kill that finds its process gone sends no kill, and so starts no kill scan: pid 300's
// pidfd reads it exited, as an exited process its parent has not reaped, at each reading at the
// mark. Once a process the kill reaches is there, its first kill starts one.
func TestMemoryGuardStartsNoKillScanWhereTheKillFoundTheProcessGone(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(2*gib), fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 600 * mib})
	pod.setAnon(3500 * mib)
	h := newIssueHarness(t, pod, protect("tester", 100))
	h.signal.exit(300)
	h.run()
	h.tick()
	h.tick()
	h.requireKilled()
	if kills := withTrigger(processesLines(t, h), "kill"); len(kills) != 0 {
		t.Fatalf("the kill lines are %+v, want none: no kill was sent", kills)
	}

	pod.remove(300)
	pod.add(fakeProcess{pid: 301, ppid: 100, args: []string{"python3", "grow.py"}, anon: 600 * mib})
	h.tick()
	h.requireKilled(301)
	killAt := stamp(h.clock.Now())
	h.tick()
	if kills := withTrigger(processesLines(t, h), "kill"); len(kills) != 1 || kills[0].at != killAt {
		t.Fatalf("the kill lines are %+v, want one at %s", kills, killAt)
	}
}

// No scan starts between a reading at or above the mark and its kill: the reading at the mark, which
// crosses the whole band within one interval, is the stay's first and a new high of the hour, and
// the kill's scan starts after the kill, its every smaps read after it, while the band's and the
// hour's starts find the slot busy and count in its line's left_out. Where a scan runs as the guard
// opens its target, the rig lets it finish first, so a scan started before the kill would show its
// reads before it.
func TestMemoryGuardSendsTheKillAtTheMarkBeforeItStartsAScan(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(2*gib), fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "grow.py"}, anon: 600 * mib})
	pod.setAnon(1000 * mib)
	h := newIssueHarness(t, pod, protect("tester", 100))
	reads := recordReads(h)
	h.signal.onOpen = func(int) { h.g.scans.Wait() }
	h.run()
	before := len(reads())
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300)
	markAt := stamp(h.clock.Now())
	scanned := 0
	for _, r := range reads()[before:] {
		if !r.scan {
			continue
		}
		scanned++
		if r.killsBefore != 1 {
			t.Fatalf("at the reading at the mark a scan read the smaps %+v, want each after the kill", reads()[before:])
		}
	}
	if scanned == 0 {
		t.Fatalf("at the reading at the mark no scan read a smaps, want the kill's scan's reads")
	}
	h.tick()
	if kills := withTrigger(processesLines(t, h), "kill"); len(kills) != 1 || kills[0].at != markAt || kills[0].reading != 3500*mib || kills[0].leftOut != 2 {
		t.Fatalf("the kill lines are %+v, want one at %s of the reading %d with left_out=2", kills, markAt, 3500*mib)
	}
}

// The guard starts a scan after each stopped line it writes, after that line's own reads, and none
// for a stop it counts in a later line's left_out: the first stop writes its line, and its scan
// reads every process after the line's reads; the stops of the next three crossings within the
// minute write no line and start no scan; the first stop past the minute writes its line and starts
// one.
func TestMemoryGuardScansAfterEachStoppedLineItWritesAndNotForAStopItLeavesOut(t *testing.T) {
	h := newIssueHarness(t, underTheFloor(t), protect("tester", 100))
	reads := recordReads(h)
	h.run()
	firstStop := stamp(h.clock.Now())
	atStop := reads()
	firstScan := slices.IndexFunc(atStop, func(r smapsReadAt) bool { return r.scan })
	agentRead := slices.IndexFunc(atStop, func(r smapsReadAt) bool { return !r.scan && r.pid == 100 })
	if firstScan < 0 || agentRead < 0 || agentRead > firstScan || slices.ContainsFunc(atStop[firstScan:], func(r smapsReadAt) bool { return !r.scan }) {
		t.Fatalf("at the first stop the reads were %+v, want the stopped line's read of the agent and every read of the loop before the scan's first", atStop)
	}
	for range 3 {
		h.pod.setAnon(3400 * mib)
		h.tick()
		h.pod.setAnon(3500 * mib)
		h.tick()
	}
	h.pod.setAnon(3400 * mib)
	h.tick()
	h.pod.setAnon(3500 * mib)
	h.tickAfter(stoppedEvery)
	secondStop := stamp(h.clock.Now())
	h.tick()

	stopped := h.log.with("stopped ")
	stops := withTrigger(processesLines(t, h), "stopped")
	if len(stopped) != 2 || !slices.Equal(atsOf(stops), []string{firstStop, secondStop}) {
		t.Fatalf("the stopped lines are %q and their scans' lines are at %q, want two of each, at %s and %s", stopped, atsOf(stops), firstStop, secondStop)
	}
	all := h.log.all()
	for i, stop := range stops {
		if slices.Index(all, stop.line) < slices.Index(all, stopped[i]) {
			t.Fatalf("the line of stop %d's scan comes before its stopped line; the log:\n%s", i, strings.Join(all, "\n"))
		}
	}
}

// An hour or a band scan that would start while another runs starts none and counts in the next
// processes line's left_out: the test holds the band scan of a stay's first reading, also a new
// high of the hour, whose hour start finds the slot busy; a reading below the band's start ends the
// stay, and the next stay's first reading, below the hour's high, finds it busy too. The held scan's
// line counts both, and the line after it counts none.
func TestMemoryGuardCountsADroppedHourOrBandScanInTheNextLinesLeftOut(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(2*gib), fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "work.py"}, anon: 600 * mib})
	pod.setAnon(1000 * mib)
	h := newIssueHarness(t, pod, protect("tester", 100))
	hold := holdScan(h)
	h.run()
	hold.arm(h)
	pod.setAnon(3200 * mib)
	h.tick()
	hold.reached(t)
	pod.setAnon(2000 * mib)
	h.tick()
	pod.setAnon(3100 * mib)
	h.tick()
	hold.free(h)
	pod.setAnon(2000 * mib)
	h.tick()
	pod.setAnon(3100 * mib)
	h.tick()
	h.tick()

	var got []string
	for _, l := range processesLines(t, h) {
		got = append(got, fmt.Sprintf("%s reading=%d left_out=%d", l.trigger, l.reading, l.leftOut))
	}
	want := []string{
		fmt.Sprintf("hour reading=%d left_out=0", 1000*mib),
		fmt.Sprintf("band reading=%d left_out=2", 3200*mib),
		fmt.Sprintf("band reading=%d left_out=0", 3100*mib),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the processes lines are %q, want %q; the log:\n%s", got, want, strings.Join(h.log.all(), "\n"))
	}
}

// A kill's scan that finds the slot busy starts at the first reading after the running scan ends,
// once that reading's takeScan has written the running scan's line: the test holds a stay's band
// scan through the rise's first kill and the reading after it, whose killed process has not exited,
// and lets it end. The kill's line comes after the band's, with the reading it started at.
func TestMemoryGuardStartsAKillScanThatFoundTheSlotBusyAtTheFirstReadingAfterTheScanEnds(t *testing.T) {
	pod, h, hold, _ := quietStay(t, 600*mib, func(h *harness) { h.signal.onKill = func(int) bool { return false } })
	before := len(processesLines(t, h))
	hold.arm(h)
	pod.setAnon(3300 * mib)
	h.tick()
	bandAt := stamp(h.clock.Now())
	hold.reached(t)
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300)
	killAt := stamp(h.clock.Now())
	h.tick()
	if got := processesLines(t, h); len(got) != before {
		t.Fatalf("while the scan is held the guard wrote the processes lines %+v", got[before:])
	}
	hold.free(h)
	pod.setAnon(3520 * mib)
	h.tickAfter(time.Second)
	startedAt := stamp(h.clock.Now())
	h.tick()

	got := processesLines(t, h)[before:]
	if len(got) != 2 || got[0].trigger != "band" || got[0].at != bandAt || got[1].trigger != "kill" || got[1].at != startedAt ||
		got[1].reading != 3520*mib || startedAt == killAt {
		t.Fatalf("the processes lines are %+v, want the band's at %s and then the kill's at %s, of the reading %d, not at the kill's %s",
			got, bandAt, startedAt, 3520*mib, killAt)
	}
}

// Of the kill and stopped starts that come while a scan is held, the newest alone is kept: one scan,
// of its trigger, after both decision lines, with left_out 0, since no hour or band start comes
// while the scan is held. A kill start then a stopped start: the rise's first kill, and the stopped
// line of the wait that passed with the reading not fallen. A stopped start then a kill start: a
// give-up, a dip below the mark inside the band, and the first kill of the next rise; and, in an
// issue pod's guard, a give-up and then the first kill of the next step, at a reading 1% of the
// limit above the give-up's, of the process that grew by 1% of the limit since it
// (rule=since-stop), with the reading never below the mark.
func TestMemoryGuardKeepsOnlyTheNewestPendingKillOrStoppedScan(t *testing.T) {
	// requireOnePending fails unless the processes lines after h's first before are the held band
	// scan's and one more, of trigger, started at the reading at at, after each decision line that
	// starts with a prefix of decisions, with left_out 0.
	requireOnePending := func(t *testing.T, h *harness, before int, trigger, at string, decisions ...string) {
		t.Helper()
		got := processesLines(t, h)[before:]
		if len(got) != 2 || got[0].trigger != "band" || got[1].trigger != trigger || got[1].at != at || got[1].leftOut != 0 {
			t.Fatalf("the processes lines are %+v, want the held band scan's and one of trigger %s at %s with left_out=0; the log:\n%s",
				got, trigger, at, strings.Join(h.log.all(), "\n"))
		}
		pending := slices.Index(h.log.all(), got[1].line)
		for _, decision := range decisions {
			if at := logIndex(h, decision); at < 0 || at > pending {
				t.Fatalf("the line %q is not before the pending scan's line; the log:\n%s", decision, strings.Join(h.log.all(), "\n"))
			}
		}
	}

	t.Run("a kill start then a stopped start", func(t *testing.T) {
		pod, h, hold, _ := quietStay(t, 600*mib, func(h *harness) { h.signal.onKill = exitFreeing(h.pod, 0) })
		before := len(processesLines(t, h))
		hold.arm(h)
		pod.setAnon(3300 * mib)
		h.tick()
		hold.reached(t)
		pod.setAnon(3500 * mib)
		h.tick()
		h.requireKilled(300)
		h.tick()
		h.tickAfter(harnessStart.Wait)
		if got := h.log.with("stopped "); len(got) != 1 || !strings.Contains(got[0], " reason=not fallen ") {
			t.Fatalf("the stopped lines are %q, want one with reason not fallen", got)
		}
		hold.free(h)
		h.tick()
		started := stamp(h.clock.Now())
		h.tick()
		requireOnePending(t, h, before, "stopped", started, "ended pid=300 ", "stopped for this rise ")
	})

	t.Run("a stopped start then a kill start", func(t *testing.T) {
		pod, h, hold, other := quietStay(t, 300*mib, nil)
		before := len(processesLines(t, h))
		hold.arm(h)
		pod.setAnon(3300 * mib)
		h.tick()
		hold.reached(t)
		pod.setAnon(3500 * mib)
		h.tick()
		if got := h.log.with("stopped "); len(got) != 1 || !strings.Contains(got[0], " reason=nothing to end ") {
			t.Fatalf("the stopped lines are %q, want one with reason nothing to end", got)
		}
		pod.resize(other, 500*mib)
		pod.setAnon(3300 * mib)
		h.tick()
		pod.setAnon(3500 * mib)
		h.tick()
		h.requireKilled(300)
		hold.free(h)
		h.tick()
		started := stamp(h.clock.Now())
		h.tick()
		requireOnePending(t, h, before, "kill", started, "stopped for this rise ", "ended pid=300 ")
	})

	t.Run("a stopped start then the kill of the next step after the give-up", func(t *testing.T) {
		pod, h, hold, other := quietStay(t, 300*mib, nil)
		before := len(processesLines(t, h))
		hold.arm(h)
		pod.setAnon(3300 * mib)
		h.tick()
		hold.reached(t)
		pod.setAnon(3500 * mib)
		h.tick()
		if got := h.log.with("stopped "); len(got) != 1 || !strings.Contains(got[0], " reason=nothing to end ") {
			t.Fatalf("the stopped lines are %q, want one with reason nothing to end", got)
		}
		// 60 MiB more than at the give-up, and a reading 42 MiB above it: both 1% of the limit,
		// 40.96 MiB, or more.
		pod.resize(other, 360*mib)
		pod.setAnon(3542 * mib)
		h.tick()
		h.requireKilled(300)
		requireEndedWith(h, 300, " rule=since-stop sizes=reading ")
		hold.free(h)
		h.tick()
		started := stamp(h.clock.Now())
		h.tick()
		requireOnePending(t, h, before, "kill", started, "stopped for this rise ", "ended pid=300 ")
	})
}

// A scan that ends after the guard is cancelled has its line, written once, when Run returns: the
// test holds a band scan, cancels the guard's context, lets the scan end and advances no clock, so
// no reading takes the scan.
func TestMemoryGuardWritesTheLineOfAScanThatEndsAfterTheGuardIsCancelled(t *testing.T) {
	pod, h, hold, _ := quietStay(t, 600*mib, nil)
	before := len(processesLines(t, h))
	hold.arm(h)
	pod.setAnon(3300 * mib)
	h.tick()
	heldAt := stamp(h.clock.Now())
	hold.reached(t)
	h.cancel()
	hold.let()
	testwait.Receive(t, "Run's return after its context ended", h.done)
	if got := processesLines(t, h)[before:]; len(got) != 1 || got[0].trigger != "band" || got[0].at != heldAt || got[0].reading != 3300*mib {
		t.Fatalf("after Run returned the new processes lines are %+v, want the held scan's alone, at %s", got, heldAt)
	}
}

// A finished scan keeps the slot until takeScan has written its line: the band scan of a stay's
// first reading, held, ends at the next stay's first reading after that reading's takeScan, as the
// guard's loop reads its first smaps there; the band start later in that reading finds the slot
// busy and counts in the first scan's line, which the reading after writes with its own start
// reading before it starts the next band scan. Two scans of two start readings, two lines.
//
// The stay's first agent base is the first scan's that started in the stay (keepAgentBases): the
// held scan started in the stay that the dip below the band ended, so the new stay's base is the
// agent's size its next scan read, 2148 MiB, and not the 2048 MiB the held one read, and a later
// band scan of the same stay does not move it.
func TestMemoryGuardKeepsAFinishedScanUntilTakeScanWritesItsLine(t *testing.T) {
	var endScan atomic.Bool
	var hold *scanHold
	pod, h, held, _ := quietStay(t, 600*mib, func(h *harness) {
		h.g.classify = classifyAgents(map[int]Class{100: agentOf("tester")})
		h.g.smapsRead = func(int) {
			if endScan.CompareAndSwap(true, false) {
				hold.let()
				h.g.scans.Wait()
			}
		}
	})
	hold = held
	before := len(processesLines(t, h))
	hold.arm(h)
	pod.setAnon(3300 * mib)
	h.tick()
	firstAt := stamp(h.clock.Now())
	hold.reached(t)
	pod.setAnon(2000 * mib)
	h.tick()
	endScan.Store(true)
	pod.setAnon(3300 * mib)
	h.tick()
	// The held scan read the agent at 2048 MiB; every later scan reads it at 2148 MiB.
	pod.add(agent(2*gib + 100*mib))
	if endScan.Load() {
		t.Fatalf("the stay's first reading read no smaps, so the held scan did not end at it")
	}
	h.scansHeld = false
	if got := processesLines(t, h)[before:]; len(got) != 0 {
		t.Fatalf("the reading the held scan ended at wrote the processes lines %+v, want none until the next reading's takeScan", got)
	}
	pod.setAnon(3350 * mib)
	h.tick()
	h.tick()

	var got []string
	for _, l := range processesLines(t, h)[before:] {
		got = append(got, fmt.Sprintf("%s reading=%d left_out=%d", l.trigger, l.reading, l.leftOut))
	}
	want := []string{fmt.Sprintf("band reading=%d left_out=1", 3300*mib), fmt.Sprintf("band reading=%d left_out=0", 3350*mib)}
	if !slices.Equal(got, want) || processesLines(t, h)[before].at != firstAt {
		t.Fatalf("the processes lines are %q, the first at %s, want %q", got, firstAt, want)
	}

	agentKey := procKey{pid: 100, start: 1000}
	if base, based := h.g.agentBases[agentKey]; !based || !h.g.agentBased || base != 2*gib+100*mib {
		t.Fatalf("the stay's agent base is %d (kept %t, the stay's base taken %t), want %d, the stay's first scan's",
			base, based, h.g.agentBased, 2*gib+100*mib)
	}
	pod.add(agent(2*gib + 200*mib))
	h.tickAfter(bandScanEvery)
	h.tick()
	if bands := withTrigger(processesLines(t, h)[before:], "band"); len(bands) != 3 {
		t.Fatalf("the band lines are %+v, want a third scan of the stay", bands)
	}
	if base := h.g.agentBases[agentKey]; base != 2*gib+100*mib {
		t.Fatalf("after the stay's third scan the agent base is %d, want the first scan's %d", base, 2*gib+100*mib)
	}
}

// The guard's loop never waits for a scan: with a scan held on a blocked smaps read and a harness
// that does not wait for the guard's scans (scansHeld), the readings come at their interval and the
// reading at the mark sends its kill, while the held scan has written nothing.
func TestMemoryGuardTakesItsReadingsAndSendsItsKillsWhileAScanIsHeld(t *testing.T) {
	pod, h, hold, _ := quietStay(t, 600*mib, nil)
	before := len(processesLines(t, h))
	hold.arm(h)
	pod.setAnon(3300 * mib)
	h.tick()
	hold.reached(t)
	for i := range 3 {
		h.tick()
		if h.pending.d != harnessStart.Interval {
			t.Fatalf("after reading %d with the scan held the guard waits %s, want its interval %s", i, h.pending.d, harnessStart.Interval)
		}
	}
	pod.setAnon(3500 * mib)
	h.tick()
	h.requireKilled(300)
	if got := processesLines(t, h)[before:]; len(got) != 0 {
		t.Fatalf("while the scan is held the guard wrote the processes lines %+v", got)
	}
	hold.free(h)
	h.tick()
	if got := withTrigger(processesLines(t, h)[before:], "band"); len(got) != 1 {
		t.Fatalf("once the held scan ended its lines are %+v, want one", got)
	}
}

// A reading that is both a new high of the hour and the first of a stay in the band starts one scan,
// the band's, and the hour's start finds the slot busy and counts in that scan's line; the hour's
// scan starts at the next new high.
func TestMemoryGuardStartsOneScanForAReadingThatIsAnHourHighAndTheBandsFirst(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(2*gib), fakeProcess{pid: 300, ppid: 100, args: []string{"python3", "work.py"}, anon: 600 * mib})
	pod.setAnon(1000 * mib)
	h := newIssueHarness(t, pod, protect("tester", 100)).run()
	pod.setAnon(3200 * mib)
	h.tick()
	pod.setAnon(3150 * mib)
	h.tick()
	pod.setAnon(3300 * mib)
	h.tick()
	h.tick()

	var got []string
	for _, l := range processesLines(t, h) {
		got = append(got, fmt.Sprintf("%s reading=%d left_out=%d", l.trigger, l.reading, l.leftOut))
	}
	want := []string{
		fmt.Sprintf("hour reading=%d left_out=0", 1000*mib),
		fmt.Sprintf("band reading=%d left_out=1", 3200*mib),
		fmt.Sprintf("hour reading=%d left_out=0", 3300*mib),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the processes lines are %q, want %q; the log:\n%s", got, want, strings.Join(h.log.all(), "\n"))
	}
}

// The processes line names each process of 16 MiB or more, the largest first and of equal sizes the
// lower pid first, 64 at most, and counts the rest: of 70 processes of 16 MiB or more, one of them
// of exactly 16 MiB and the others in pairs of equal sizes but the largest, and 10 below 16 MiB, one
// of them 1 KiB under it, the line names 64 in that order and counts the other 16 in the rest, their
// bytes summed. With the six largest gone, the next hour scan names the 64 left, the one of exactly
// 16 MiB last, and not the one 1 KiB under it.
func TestMemoryGuardProcessesLineNamesAtMost64ProcessesOf16MiBOrMoreTheLargestFirst(t *testing.T) {
	type proc struct {
		pid  int
		size uint64
	}
	var procs []proc
	for i := range 70 {
		procs = append(procs, proc{1000 + i, 16*mib + uint64((i+1)/2)*mib})
	}
	procs = append(procs, proc{2000, 16*mib - kib})
	for i := range 9 {
		procs = append(procs, proc{2001 + i, uint64(i+1) * mib})
	}
	pod := newFakePod(t)
	for _, p := range procs {
		pod.add(fakeProcess{pid: p.pid, ppid: 1, name: "w", exe: fmt.Sprintf("/usr/bin/w%d", p.pid), anon: p.size})
	}
	pod.setAnon(1000 * mib)
	h := newIssueHarness(t, pod, protect("tester")).run()
	h.tick()

	// requireLine fails unless line names the first 64 of ps, ordered as the line orders them, and
	// counts the rest.
	requireLine := func(line processesRead, ps []proc) {
		t.Helper()
		order := slices.Clone(ps)
		slices.SortFunc(order, func(x, y proc) int { return cmp.Or(cmp.Compare(y.size, x.size), cmp.Compare(x.pid, y.pid)) })
		var want []string
		var restBytes, total uint64
		for i, p := range order {
			total += p.size
			if i < 64 && p.size >= 16*mib {
				want = append(want, listed(p.pid, "tester", p.size, fmt.Sprintf("w%d", p.pid)))
			} else {
				restBytes += p.size
			}
		}
		if line.named != len(want) || !slices.Equal(line.entries(), want) || line.restCount != len(order)-len(want) ||
			line.restBytes != restBytes || line.roles["tester"] != (roleSum{Count: len(order), Bytes: total}) {
			t.Fatalf("the processes line is %q, want the %d named\n%s\nand %d in the rest of %d bytes", line.line, len(want),
				strings.Join(want, "\n"), len(order)-len(want), restBytes)
		}
	}
	lines := processesLines(t, h)
	if len(lines) != 1 {
		t.Fatalf("the processes lines are %+v, want the first hour scan's alone", lines)
	}
	requireLine(lines[0], procs)
	if lines[0].named != 64 || lines[0].restCount != 16 {
		t.Fatalf("the processes line names %d and counts %d in the rest, want 64 and 16", lines[0].named, lines[0].restCount)
	}

	for _, pid := range []int{1064, 1065, 1066, 1067, 1068, 1069} {
		pod.remove(pid)
	}
	left := slices.DeleteFunc(slices.Clone(procs), func(p proc) bool { return p.pid >= 1064 && p.pid < 2000 })
	// A new high 1% of the limit above the first starts the next hour scan.
	pod.setAnon(1100 * mib)
	h.tick()
	h.tick()
	lines = processesLines(t, h)
	if len(lines) != 2 {
		t.Fatalf("the processes lines are %+v, want two", lines)
	}
	requireLine(lines[1], left)
	if n := len(lines[1].processes); n != 64 || lines[1].processes[n-1].String() != listed(1000, "tester", 16*mib, "w1000") {
		t.Fatalf("the second line names %q, want 64, the one of exactly 16 MiB last", lines[1].entries())
	}
}

// The line names 64 processes whatever their names' lengths: of 65 processes of 16 MiB or more, each
// named by 255 bytes of quotes, backslashes and `<`, the line names the 64 largest, a JSON parser
// reads each name back exactly as the guard names the process (processName), it counts the 65th in
// rest_count and rest_bytes, and the whole line is under 40,000 bytes.
func TestMemoryGuardProcessesLineNamesTheLargest64WithLongNames(t *testing.T) {
	pod := newFakePod(t)
	names := map[int]string{}
	patterns := []string{`"\<`, `\<"`, `<"\`}
	for i := range 65 {
		pid := 1000 + i
		names[pid] = strings.Repeat(patterns[i%len(patterns)], 85)
		pod.add(fakeProcess{pid: pid, ppid: 1, name: "w", exe: "/usr/bin/" + names[pid], anon: 16*mib + uint64(i)*mib})
	}
	pod.setAnon(1000 * mib)
	h := newIssueHarness(t, pod, protect("tester")).run()
	h.tick()

	lines := processesLines(t, h)
	if len(lines) != 1 {
		t.Fatalf("the processes lines are %d, want the hour scan's alone", len(lines))
	}
	got := lines[0]
	t.Logf("the line is %d bytes", len(got.line))
	if len(got.line) >= 40000 {
		t.Fatalf("the line is %d bytes, want under 40,000", len(got.line))
	}
	var want []string
	for pid := 1064; pid > 1000; pid-- {
		if name := processName(&Process{Name: "w", Exe: "/usr/bin/" + names[pid]}); name != names[pid] || len(name) != 255 {
			t.Fatalf("the guard names pid %d %q, want its 255 bytes %q whole", pid, name, names[pid])
		}
		want = append(want, listed(pid, "tester", 16*mib+uint64(pid-1000)*mib, names[pid]))
	}
	if got.named != 64 || !slices.Equal(got.entries(), want) || got.restCount != 1 || got.restBytes != 16*mib {
		t.Fatalf("the line names %d processes and counts %d in the rest of %d bytes, want the 64 largest, each by its name whole, and pid 1000's 16 MiB in the rest",
			got.named, got.restCount, got.restBytes)
	}
}

// Each process the line names carries cpu_ms, its CPU time in milliseconds: the utime plus the
// stime of the stat the scan listed it by, in clock ticks of 10 ms. python's stat holds 1234 and
// 567 ticks, so 18,010 ms, and the agent's the fixture's 5 and 3, so 80 ms. grow's stat holds `-`
// for its utime, which no kernel writes: the scan still lists it and sizes it by its smaps, and its
// cpu_ms is JSON null, not 0, since its CPU time did not read.
func TestMemoryGuardProcessesLineGivesEachProcessItsCPUTime(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(gib),
		fakeProcess{pid: 200, ppid: 100, args: []string{"python3", "-c", "work()"}, anon: 500 * mib},
		fakeProcess{pid: 300, ppid: 100, args: []string{"grow"}, anon: 300 * mib})
	pod.setCPU(200, "1234", "567")
	pod.setCPU(300, "-", "3")
	pod.setAnon(2000 * mib)
	h := newIssueHarness(t, pod, protect("tester", 100)).run()
	h.tick()

	lines := processesLines(t, h)
	if len(lines) != 1 {
		t.Fatalf("the processes lines are %+v, want the hour scan's alone", lines)
	}
	var got []string
	for _, p := range lines[0].processes {
		got = append(got, cpuOf(p))
	}
	if want := []string{"100:80", "200:18010", "300:null"}; !slices.Equal(got, want) {
		t.Fatalf("the processes line %q gives the CPU times %q, want %q", lines[0].line, got, want)
	}
}

// The list stops before an entry that would make the line 40,000 bytes or more, in the guard's line
// and in the guest watch's alike, and counts that process and every one after it in the rest: 64
// processes of 100 MiB and 1,000,000 ms of CPU, each with a pid of 7 digits and a name of 255
// quotes, each of which its JSON doubles, beside one process of each of five other roles and one of
// no role. Of a role of 32 characters, the longest claim.IsRoleName takes, the 64 would make a line
// of about 40,090 bytes, so it names 63 and counts 7 in the rest, every role's total still over all
// 70 processes; of the role `tester` the 64 make about 38,400, and it names them all.
func TestProcessesLinesStopTheirListsBefore40000Bytes(t *testing.T) {
	name := strings.Repeat(`"`, 255)
	at := stamp(testStart)
	heads := map[string]string{
		linePrefix:  fmt.Sprintf(processesLine, triggerStopped, at, at, 3500*mib, podLimit),
		guestPrefix: fmt.Sprintf(guestProcessesLine, triggerKill, at, at, strconv.FormatUint(3500*mib, 10), strconv.FormatUint(podLimit, 10)),
	}
	for _, tc := range []struct {
		role  string
		named int
	}{{"a-role-name-of-thirty-two-letter", 63}, {"tester", 64}} {
		var ps []scannedProcess
		add := func(pid int, role string) {
			ps = append(ps, scannedProcess{key: procKey{pid: pid}, class: Class{Role: role}, size: 100 * mib, executable: name, cpuTicks: 100_000, cpuRead: true})
		}
		for i := range 64 {
			add(4_194_000+i, tc.role)
		}
		for i, other := range []string{"architect", "planner", "implementer", "reviewer", "merger", ""} {
			add(4_194_100+i, other)
		}
		for prefix, head := range heads {
			line := processesLineOf(head, ps, 99_999, 99_999)
			t.Logf("role %q, prefix %q: the line is %d bytes", tc.role, prefix, len(line))
			if len(line) >= 40000 {
				t.Fatalf("role %q, prefix %q: the line is %d bytes, want under 40,000", tc.role, prefix, len(line))
			}
			got := parseProcessesLine(t, prefix, line)
			rest := len(ps) - tc.named
			last := got.processes[len(got.processes)-1]
			if got.named != tc.named || len(got.processes) != tc.named || got.restCount != rest || got.restBytes != uint64(rest)*100*mib ||
				got.roles[tc.role] != (roleSum{Count: 64, Bytes: 64 * 100 * mib}) || got.noRole != (roleSum{Count: 1, Bytes: 100 * mib}) ||
				last.PID != 4_194_000+tc.named-1 || last.Executable != name || last.CPUMilliseconds == nil || *last.CPUMilliseconds != 1_000_000 {
				t.Fatalf("role %q, prefix %q: the line names %d (%d entries), counts %d in the rest of %d bytes, gives the role %+v and no role %+v, its last entry %+v; "+
					"want %d named, %d in the rest of %d bytes, the role's 64 and no role's 1 counted whole, and the last pid %d with its name whole and cpu_ms 1000000",
					tc.role, prefix, got.named, len(got.processes), got.restCount, got.restBytes, got.roles[tc.role], got.noRole, last,
					tc.named, rest, uint64(rest)*100*mib, 4_194_000+tc.named-1)
			}
		}
	}
}

// Each role's count and sum, and no role's, are over every process the scan read, named or past the
// cap or below 16 MiB: 66 processes of 16 MiB or more, of the tester, the reviewer and no role, and
// five below it. The line names 64, the tester's two smallest of 17 MiB past the cap.
func TestMemoryGuardProcessesLineSumsEachRoleOverTheNamedAndTheRest(t *testing.T) {
	pod := newFakePod(t)
	roles := map[int]string{}
	add := func(pid int, role string, size uint64) {
		roles[pid] = role
		pod.add(fakeProcess{pid: pid, ppid: 1, name: "w", exe: fmt.Sprintf("/usr/bin/w%d", pid), anon: size})
	}
	add(200, "tester", 32*mib)
	add(201, "tester", 20*mib)
	add(202, "tester", mib)
	add(203, "tester", 2*mib)
	add(204, "tester", 3*mib)
	for pid := 300; pid < 362; pid++ {
		add(pid, "tester", 17*mib)
	}
	add(210, "reviewer", 64*mib)
	add(211, "reviewer", 4*mib)
	add(220, "", 40*mib)
	add(221, "", 5*mib)
	classify := func(t *Table) map[int]Class {
		out := map[int]Class{}
		for _, p := range t.Processes() {
			out[p.PID] = Class{Role: roles[p.PID]}
		}
		return out
	}
	pod.setAnon(1000 * mib)
	h := newIssueHarness(t, pod, classify).run()
	h.tick()

	lines := processesLines(t, h)
	if len(lines) != 1 {
		t.Fatalf("the processes lines are %+v, want the hour scan's alone", lines)
	}
	got := lines[0]
	wantRoles := map[string]roleSum{
		"tester":   {Count: 67, Bytes: (32 + 20 + 1 + 2 + 3 + 62*17) * mib},
		"reviewer": {Count: 2, Bytes: 68 * mib},
	}
	if got.named != 64 || got.restCount != 7 || got.restBytes != (2*17+5+4+3+2+1)*mib || !maps.Equal(got.roles, wantRoles) ||
		got.noRole != (roleSum{Count: 2, Bytes: 45 * mib}) {
		t.Fatalf("the processes line is %q, want 64 named, 7 in the rest of %d bytes, the roles %+v and no role's 2 of %d bytes",
			got.line, (2*17+5+4+3+2+1)*mib, wantRoles, 45*mib)
	}
	want := []string{listed(210, "reviewer", 64*mib, "w210"), listed(220, "", 40*mib, "w220"), listed(200, "tester", 32*mib, "w200"), listed(201, "tester", 20*mib, "w201")}
	if entries := got.entries(); !slices.Equal(entries[:4], want) || entries[63] != listed(359, "tester", 17*mib, "w359") {
		t.Fatalf("the line names %q, want %q first and pid 359 last", entries, want)
	}
}

// A JSON parser reads back a name that holds a quote, a backslash, a comma, a space and JSON's own
// closing brackets exactly as the guard names the process (processName), and the fields after it in
// the list as they are.
func TestMemoryGuardProcessesLineParsesBackANameWithAQuoteABackslashACommaAndASpace(t *testing.T) {
	const name = `my "tool\x, v2 }] <beta>`
	pod := newFakePod(t)
	pod.add(
		fakeProcess{pid: 200, ppid: 1, name: "tool", exe: "/opt/bin/" + name, anon: 32 * mib},
		fakeProcess{pid: 201, ppid: 1, args: []string{"python3", "b.py"}, anon: 20 * mib},
	)
	pod.setAnon(1000 * mib)
	h := newIssueHarness(t, pod, protect("tester")).run()
	h.tick()

	if got := processName(&Process{Name: "tool", Exe: "/opt/bin/" + name}); got != name {
		t.Fatalf("the guard names the process %q, want %q as it is", got, name)
	}
	lines := processesLines(t, h)
	want := []string{listed(200, "tester", 32*mib, name), listed(201, "tester", 20*mib, "python3")}
	if len(lines) != 1 || !slices.Equal(lines[0].entries(), want) {
		t.Fatalf("the processes lines are %+v, want one naming %q", lines, want)
	}
}

// A role named none and no role never share a total: a process of the role `none` and one of no
// role, each of 32 MiB, and one more of each below 16 MiB. The list gives the first `"role":"none"`
// and the second `"role":null`, roles gives `none` its count of 2 and its bytes, and no_role gives
// its own count of 2 and bytes.
func TestMemoryGuardProcessesLineKeepsARoleNamedNoneApartFromNoRole(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		fakeProcess{pid: 200, ppid: 1, args: []string{"python3", "a.py"}, anon: 32 * mib},
		fakeProcess{pid: 201, ppid: 1, args: []string{"python3", "b.py"}, anon: 8 * mib},
		fakeProcess{pid: 210, ppid: 1, args: []string{"node", "c.js"}, anon: 32 * mib},
		fakeProcess{pid: 211, ppid: 1, args: []string{"node", "d.js"}, anon: 4 * mib},
	)
	classify := func(t *Table) map[int]Class {
		out := map[int]Class{}
		for _, p := range t.Processes() {
			if p.PID < 210 {
				out[p.PID] = Class{Role: "none"}
			}
		}
		return out
	}
	pod.setAnon(1000 * mib)
	h := newIssueHarness(t, pod, classify).run()
	h.tick()

	lines := processesLines(t, h)
	want := []string{listed(200, "none", 32*mib, "python3"), listed(210, "", 32*mib, "node")}
	if len(lines) != 1 || !slices.Equal(lines[0].entries(), want) {
		t.Fatalf("the processes lines are %+v, want one naming %q", lines, want)
	}
	if got := lines[0]; !maps.Equal(got.roles, map[string]roleSum{"none": {Count: 2, Bytes: 40 * mib}}) || got.noRole != (roleSum{Count: 2, Bytes: 36 * mib}) ||
		!strings.Contains(got.line, `"role":"none"`) || !strings.Contains(got.line, `"role":null`) {
		t.Fatalf("the processes line is %q, want the role none's 2 of %d bytes in roles and no role's 2 of %d bytes in no_role", got.line, 40*mib, 36*mib)
	}
}

// No processes line holds a process's arguments: not a token, not a script's text, not a password
// in a URL, whatever line names the process, by its executable alone.
func TestMemoryGuardProcessesLineHoldsNoArgument(t *testing.T) {
	token := "ghp_" + strings.Repeat("A1", 18)
	pod := newFakePod(t)
	pod.add(
		agent(2*gib),
		fakeProcess{pid: 900, ppid: 100, exe: "/usr/bin/python3.13", anon: 600 * mib,
			args: []string{"python3", "-c", "import os\nprint(1)", "--token", token}},
		fakeProcess{pid: 901, ppid: 100, anon: 300 * mib, args: []string{"curl", "-H", "Bearer", "http://u:SECRETPASS"}},
	)
	pod.setAnon(2000 * mib)
	h := newIssueHarness(t, pod, protect("tester", 100)).run()
	pod.setAnon(3200 * mib)
	h.tick()
	h.tick()

	lines := processesLines(t, h)
	want := []string{listed(100, "tester", 2*gib, "omp"), listed(900, "tester", 600*mib, "python3.13"), listed(901, "tester", 300*mib, "curl")}
	if len(lines) < 2 {
		t.Fatalf("the processes lines are %+v, want the hour's and the band's", lines)
	}
	for _, l := range lines {
		if !slices.Equal(l.entries(), want) {
			t.Fatalf("the processes line %q names %q, want %q", l.line, l.entries(), want)
		}
		for _, argument := range []string{token, "import os", "print(1)", "--token", "SECRETPASS", "Bearer", "-H", "omp --mode"} {
			if strings.Contains(l.line, argument) {
				t.Fatalf("the processes line %q holds the argument %q", l.line, argument)
			}
		}
	}
}

// A reader that counts each ended line as one stopped process, as agent-infra's
// infraPodGuardLogFilter does by `^launcher: memory guard: ended pid=[0-9]+ role=[^ ]+ `, counts no
// processes line, and still counts the guard's ended line, an agent's among them (ruleAgent).
func TestMemoryGuardProcessesLineIsNoEndedLineAndAnAgentEndedLineIs(t *testing.T) {
	filter := regexp.MustCompile(`^launcher: memory guard: ended pid=[0-9]+ role=[^ ]+ `)
	pod := newFakePod(t)
	pod.add(agent(2*gib), fakeProcess{pid: 900, ppid: 100, args: []string{"python3", "grow.py"}, anon: 1500 * mib})
	pod.setAnon(3600 * mib)
	h := newIssueHarness(t, pod, protect("tester", 100)).run()
	h.requireKilled(900)
	h.tick()

	ended := h.log.with("ended ")
	if len(ended) != 1 || !filter.MatchString(ended[0]) {
		t.Fatalf("the ended lines are %q, want one the filter counts", ended)
	}
	lines := h.log.with("processes ")
	if len(lines) == 0 {
		t.Fatalf("the guard wrote no processes line; the log:\n%s", strings.Join(h.log.all(), "\n"))
	}
	for _, line := range lines {
		if filter.MatchString(line) {
			t.Fatalf("the filter counts the processes line %q", line)
		}
	}

	agentPod := newFakePod(t)
	tester := agentProcess(100, 1500*mib)
	agentPod.add(tester, fakeProcess{pid: 300, ppid: 100, args: []string{"sleep", "600"}, anon: 100 * mib})
	ah := agentHarness(t, agentPod, map[int]Class{100: agentOf("tester")}, "tester")
	baseStay(ah)
	agentPod.resize(&tester, 2100*mib)
	agentPod.setAnon(3500 * mib)
	ah.tick()
	ah.tick()
	agentEnded := ah.log.with("ended ")
	if len(agentEnded) != 1 || !filter.MatchString(agentEnded[0]) || !strings.Contains(agentEnded[0], " rule=agent ") {
		t.Fatalf("the agent's ended lines are %q, want one of rule=agent that the filter counts", agentEnded)
	}
	agentLines := ah.log.with("processes ")
	if len(agentLines) == 0 {
		t.Fatalf("the agent's guard wrote no processes line; the log:\n%s", strings.Join(ah.log.all(), "\n"))
	}
	for _, line := range agentLines {
		if filter.MatchString(line) {
			t.Fatalf("the filter counts the processes line %q", line)
		}
	}
}
