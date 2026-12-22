package eventline_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
)

// copyRole names what a copy of this test binary does in TestAProcessCopy. A Start is once in a
// process, so each test of what Start does runs it in a copy of its own.
const copyRole = "EVENTLINE_TEST_COPY"

// startMarker is what the copy of TestNothingIsWrittenBeforeStart writes to standard error just
// before its Start, so the test reads what came before the Start apart from what came after.
const startMarker = "--- Start"

var lifetimeIDForm = regexp.MustCompile(`^[0-9a-f]{32}$`)

// TestAProcessCopy is the body of a copy of this test binary that runCopy starts with copyRole set.
// Run with copyRole unset, as every other run of the binary is, it does nothing.
func TestAProcessCopy(t *testing.T) {
	switch role := os.Getenv(copyRole); role {
	case "":
	case "start":
		log := eventline.Start(eventline.Daemon, "replica-copy")
		eventline.NewSessionStart("ses_copy").Write()
		fmt.Printf("lifetime %s %s\n", log.LifetimeID(), log.LifetimeStart().Format(time.RFC3339Nano))
	case "start twice":
		eventline.Start(eventline.Daemon, "replica-copy")
		defer func() { fmt.Printf("second Start: %v\n", recover()) }()
		eventline.Start(eventline.Daemon, "replica-copy")
	case "write before start":
		writeEachLine()
		eventline.RegisterRolesHeld(func() int { return 2 })
		fmt.Fprintln(os.Stderr, startMarker)
		eventline.Start(eventline.Listener, "replica-copy", eventline.AwaitRolesHeld())
		writeEachLine()
		eventline.RegisterRolesHeld(func() int { return 2 })
	default:
		t.Fatalf("%s=%q names no role of a copy", copyRole, role)
	}
}

// runCopy runs TestAProcessCopy alone in a copy of this test binary, in role, and answers what
// the copy wrote to standard output and to standard error, failing t if the copy failed.
func runCopy(t *testing.T, role string) (stdout, stderr string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestAProcessCopy$")
	cmd.Env = append(os.Environ(), copyRole+"="+role)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("the copy in role %q: %v\nstdout:\n%s\nstderr:\n%s", role, err, out.String(), errOut.String())
	}
	return out.String(), errOut.String()
}

// decodeLines reads text as lines of one JSON object each, failing t on any other line.
func decodeLines(t *testing.T, text string) []map[string]any {
	t.Helper()
	var entries []map[string]any
	for line := range strings.Lines(text) {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("the line %q is not one JSON object: %v", line, err)
		}
		entries = append(entries, entry)
	}
	return entries
}

// writeEachLine writes one line of each kind a program writes (kinds).
func writeEachLine() {
	for _, kind := range kinds {
		kind.write()
	}
}

// waitFor asks done until it answers true, failing t once ten seconds have passed.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("gave up waiting for %s", what)
		}
	}
}

func marks(entries []map[string]any) []map[string]any {
	var found []map[string]any
	for _, entry := range entries {
		if entry["event"] == "envoy.mark" {
			found = append(found, entry)
		}
	}
	return found
}

// lastMark is the last mark of entries, or nil where they hold none.
func lastMark(entries []map[string]any) map[string]any {
	found := marks(entries)
	if len(found) == 0 {
		return nil
	}
	return found[len(found)-1]
}

// number is entry's value of key as a JSON number, or 0 where it holds no number there.
func number(entry map[string]any, key string) float64 {
	n, _ := entry[key].(float64)
	return n
}

// Each of two processes that start makes a lifetime of its own: a different id of 32 lower-case
// hexadecimal digits, a start in RFC 3339 in UTC, and its own line sequence from 1, its mark at
// Start first. Every line carries the stamp the process's Log answers, the start in the same text
// whether written with a fraction of a second or without.
func TestTwoStartsInTwoProcessesGiveTwoLifetimeIDs(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for range 2 {
		stdout, stderr := runCopy(t, "start")
		var id, start string
		if _, err := fmt.Sscanf(stdout, "lifetime %s %s\n", &id, &start); err != nil {
			t.Fatalf("the copy's standard output %q names no lifetime: %v", stdout, err)
		}
		if !lifetimeIDForm.MatchString(id) {
			t.Errorf("LifetimeID() = %q, want 32 lower-case hexadecimal digits", id)
		}
		if _, err := time.Parse(time.RFC3339, start); err != nil || !strings.HasSuffix(start, "Z") {
			t.Errorf("LifetimeStart() = %q, want RFC 3339 in UTC (%v)", start, err)
		}
		lines := decodeLines(t, stderr)
		if len(lines) != 2 || lines[0]["event"] != "envoy.mark" || lines[1]["event"] != "envoy.session_start" {
			t.Fatalf("the copy wrote %v; want its mark at Start, then its session start", lines)
		}
		for i, line := range lines {
			if line["lifetime_id"] != id || line["lifetime_start"] != start || line["line"] != float64(i+1) ||
				line["program"] != "daemon" || line["replica"] != "replica-copy" {
				t.Errorf("line %d = %v, want the stamp of lifetime %s started %s, program daemon, replica replica-copy, line %d", i, line, id, start, i+1)
			}
		}
		if seen[id] {
			t.Fatalf("two processes started the same lifetime %s", id)
		}
		seen[id] = true
	}
}

// A process has one lifetime, so its second Start panics.
func TestASecondStartInOneProcessPanics(t *testing.T) {
	t.Parallel()
	stdout, _ := runCopy(t, "start twice")
	if !strings.HasPrefix(stdout, "second Start: ") || strings.HasPrefix(stdout, "second Start: <nil>") {
		t.Fatalf("the copy wrote %q; want the second Start's panic", stdout)
	}
}

// Before Start each write does nothing, a registration of roles held among them; after it, the
// same writes write their lines.
func TestNothingIsWrittenBeforeStart(t *testing.T) {
	t.Parallel()
	_, stderr := runCopy(t, "write before start")
	before, after, found := strings.Cut(stderr, startMarker+"\n")
	if !found {
		t.Fatalf("the copy's standard error %q holds no %q", stderr, startMarker)
	}
	if before != "" {
		t.Errorf("before its Start the copy wrote %q; want nothing", before)
	}
	var got []string
	for _, line := range decodeLines(t, after) {
		got = append(got, fmt.Sprint(line["event"]))
	}
	want := []string{"envoy.mark"}
	for _, kind := range kinds {
		want = append(want, kind.event)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("after its Start the copy wrote the events %q; want %q", got, want)
	}
}

// A program that registers no roles held marks at its Start, with line 1 and last_line 0 and no
// roles_held, and then once each interval: each mark takes the next line number and carries the
// one issued before it.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAMarkTakesTheNextLineAndCarriesTheLineIssuedBeforeIt(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", 2*time.Millisecond)
	first := lines.Entries(t)
	if len(first) == 0 {
		t.Fatal("the install wrote nothing; want its first mark")
	}
	want := map[string]any{
		"time": first[0]["time"], "severity": "INFO", "message": "envoy.mark", "event": "envoy.mark",
		"program": "dispatch", "replica": "replica-a",
		"lifetime_id": first[0]["lifetime_id"], "lifetime_start": first[0]["lifetime_start"],
		"line": float64(1), "last_line": float64(0),
	}
	if !maps.Equal(first[0], want) || !lifetimeIDForm.MatchString(fmt.Sprint(first[0]["lifetime_id"])) {
		t.Fatalf("the first mark = %v, want %v", first[0], want)
	}
	for range 3 {
		eventline.NewSessionStart("ses_a").Write()
	}
	waitFor(t, "a mark after the three lines", func() bool { return number(lastMark(lines.Entries(t)), "line") > 4 })
	for _, mark := range marks(lines.Entries(t)) {
		if _, held := mark["roles_held"]; held || mark["last_line"] != number(mark, "line")-1 {
			t.Errorf("mark %v: want last_line one below its line, and no roles_held", mark)
		}
	}
}

// The listener's Log writes no mark until the listener registers its count of roles held; that
// registration writes its first mark at once, on the next line, and every mark from then on
// carries the count as it stands.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestEveryMarkOfTheListenerCarriesTheRolesHeldItRegistered(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "replica-a", 2*time.Millisecond, eventline.AwaitRolesHeld())
	eventline.NewSessionStart("ses_a").Write()
	eventline.NewSessionEnd("ses_a", eventline.SessionEndLapsed).Write()
	if entries := lines.Entries(t); len(entries) != 2 || len(marks(entries)) != 0 {
		t.Fatalf("before the registration the Log wrote %v; want the two lines and no mark", entries)
	}
	var held atomic.Int64
	held.Store(4)
	eventline.RegisterRolesHeld(func() int { return int(held.Load()) })
	entries := lines.Entries(t)
	if len(entries) < 3 {
		t.Fatalf("the registration left %v; want its mark after the two lines", entries)
	}
	want := map[string]any{
		"time": entries[2]["time"], "severity": "INFO", "message": "envoy.mark", "event": "envoy.mark",
		"program": "listener", "replica": "replica-a",
		"lifetime_id": entries[0]["lifetime_id"], "lifetime_start": entries[0]["lifetime_start"],
		"line": float64(3), "last_line": float64(2), "roles_held": float64(4),
	}
	if !maps.Equal(entries[2], want) {
		t.Fatalf("the registration's mark = %v, want %v", entries[2], want)
	}
	held.Store(7)
	waitFor(t, "a mark with roles_held 7", func() bool { return number(lastMark(lines.Entries(t)), "roles_held") == 7 })
	for _, mark := range marks(lines.Entries(t)) {
		if count := mark["roles_held"]; count != float64(4) && count != float64(7) {
			t.Errorf("mark %v: want roles_held 4 or 7", mark)
		}
	}
}

// Roles held are registered once, and only with a Log whose start awaits them: a second
// registration, or one with a Log that already marks without them, would leave a mark of the
// lifetime without roles_held or with a count of another registry.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestRolesHeldAreRegisteredOnceAndOnlyWhereTheStartAwaitsThem(t *testing.T) {
	count := func() int { return 1 }
	t.Run("a Log that marks without them", func(t *testing.T) {
		eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
		if recovered := panics(func() { eventline.RegisterRolesHeld(count) }); recovered == nil {
			t.Fatal("RegisterRolesHeld returned; want a panic")
		}
	})
	t.Run("a second registration", func(t *testing.T) {
		eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour, eventline.AwaitRolesHeld())
		eventline.RegisterRolesHeld(count)
		if recovered := panics(func() { eventline.RegisterRolesHeld(count) }); recovered == nil {
			t.Fatal("the second RegisterRolesHeld returned; want a panic")
		}
	})
}

func panics(f func()) (recovered any) {
	defer func() { recovered = recover() }()
	f()
	return nil
}

// Lines written from many goroutines at once, of every kind, and the marks between them, take the
// numbers 1, 2, 3 and on with no gap and no repeat: one sequence for the lifetime.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestLinesFromManyGoroutinesRunOneSequenceWithTheMarks(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Millisecond)
	for round := range 3 {
		var writers sync.WaitGroup
		for range 8 {
			writers.Go(func() {
				for range 20 {
					writeEachLine()
				}
			})
		}
		writers.Wait()
		written := len(marks(lines.Entries(t)))
		waitFor(t, fmt.Sprintf("a mark after round %d", round), func() bool { return len(marks(lines.Entries(t))) > written })
	}
	entries := lines.Entries(t)
	numbers := make([]float64, 0, len(entries))
	events := map[string]bool{}
	var lastNotMark float64
	for _, entry := range entries {
		line := number(entry, "line")
		numbers = append(numbers, line)
		events[fmt.Sprint(entry["event"])] = true
		if entry["event"] != "envoy.mark" {
			lastNotMark = max(lastNotMark, line)
		}
		if entry["event"] == "envoy.mark" && entry["last_line"] != line-1 {
			t.Errorf("mark %v: want last_line one below its line", entry)
		}
	}
	slices.Sort(numbers)
	for i, line := range numbers {
		if line != float64(i+1) {
			t.Fatalf("the %d line numbers, sorted, hold %v at position %d; want 1 to %d with no gap and no repeat", len(numbers), line, i, len(numbers))
		}
	}
	if want := 3*8*20*len(kinds) + 4; len(numbers) < want {
		t.Fatalf("%d lines, want at least the %d written and four marks", len(numbers), want)
	}
	between := false
	for _, mark := range marks(entries) {
		between = between || number(mark, "line") > 1 && number(mark, "line") < lastNotMark
	}
	if !between {
		t.Errorf("no mark took a number between the other lines' numbers")
	}
	for _, kind := range kinds {
		if !events[kind.event] {
			t.Errorf("no line of %s in the sequence", kind.event)
		}
	}
}

// Each line is one JSON object on a line of its own, in the form Cloud Logging reads: time in RFC
// 3339 with nanoseconds in UTC, severity INFO, and the event name as its message.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestEachLineIsOneJSONObjectInCloudLoggingsForm(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.IntakeReceiver, "replica-a", time.Hour)
	writeEachLine()
	raw := lines.Bytes()
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		t.Fatalf("the Log wrote %q; want lines, each ended by its newline", raw)
	}
	timeForm := regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{1,9})?Z$`)
	for line := range strings.Lines(string(raw)) {
		var entry map[string]any
		decoder := json.NewDecoder(strings.NewReader(line))
		if err := decoder.Decode(&entry); err != nil || decoder.More() {
			t.Fatalf("the line %q is not one JSON object: %v", line, err)
		}
		stamped, _ := entry["time"].(string)
		if _, err := time.Parse(time.RFC3339Nano, stamped); err != nil || !timeForm.MatchString(stamped) {
			t.Errorf("time = %q, want RFC 3339 with nanoseconds in UTC: %s", stamped, line)
		}
		if entry["severity"] != "INFO" || entry["message"] != entry["event"] || entry["event"] == nil {
			t.Errorf("severity = %v, message = %v and event = %v, want INFO and the event name twice: %s", entry["severity"], entry["message"], entry["event"], line)
		}
	}
	if got := len(lines.Entries(t)); got != len(kinds)+1 {
		t.Errorf("%d lines, want the mark and one of each kind, %d", got, len(kinds)+1)
	}
}
