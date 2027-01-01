package eventline_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform/credentialformtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const copyRole = "EVENTLINE_TEST_COPY"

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
		eventline.Stop()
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
		eventline.Stop()
	default:
		t.Fatalf("%s=%q names no role of a copy", copyRole, role)
	}
}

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

func writeEachLine() {
	for _, kind := range kinds {
		kind.write()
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

func lastMark(entries []map[string]any) map[string]any {
	found := marks(entries)
	if len(found) == 0 {
		return nil
	}
	return found[len(found)-1]
}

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
	testwait.Until(t, "a mark after the three lines", func() (float64, bool) {
		line := number(lastMark(lines.Entries(t)), "line")
		return line, line > 4
	})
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
	testwait.Until(t, "a mark with roles_held 7", func() (float64, bool) {
		count := number(lastMark(lines.Entries(t)), "roles_held")
		return count, count == 7
	})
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
		testwait.Until(t, fmt.Sprintf("a mark after round %d", round), func() (int, bool) {
			now := len(marks(lines.Entries(t)))
			return now, now > written
		})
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

type heldOutput struct {
	mu      sync.Mutex
	text    bytes.Buffer
	held    chan struct{}
	waiting chan struct{}
}

func (o *heldOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	held, waiting := o.held, o.waiting
	o.waiting = nil
	o.mu.Unlock()
	if held != nil {
		if waiting != nil {
			close(waiting)
		}
		<-held
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(p)
}

func (o *heldOutput) hold() (waiting <-chan struct{}, release func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	held, first := make(chan struct{}), make(chan struct{})
	o.held, o.waiting = held, first
	var once sync.Once
	return first, func() { once.Do(func() { close(held) }) }
}

func (o *heldOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

func within(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("five seconds passed before %s", what)
	}
}

func sessionsAndLines(entries []map[string]any) []string {
	got := make([]string, 0, len(entries))
	for _, entry := range entries {
		name, ok := entry["session"]
		if !ok {
			name = entry["event"]
		}
		got = append(got, fmt.Sprintf("%v %v", name, entry["line"]))
	}
	return got
}

// A write waits for no output: while the Log's output takes nothing, each write returns at once,
// and the lines take the next numbers in the order they were written, in which the output takes
// them once it takes lines again.
//
//nolint:paralleltest // eventline.InstallForTest replaces the process's Log.
func TestAWriteWaitsForNoOutputAndTheNextLinesTakeLaterNumbers(t *testing.T) {
	output := &heldOutput{}
	log, restore := eventline.InstallForTest(eventline.Dispatch, "replica-a", output, eventline.MarkEvery(time.Hour))
	t.Cleanup(restore)
	log.Flush()
	waiting, release := output.hold()
	t.Cleanup(release)
	wrote := make(chan struct{})
	go func() {
		defer close(wrote)
		for _, session := range []string{"ses_1", "ses_2", "ses_3"} {
			eventline.NewSessionStart(session).Write()
		}
	}()
	within(t, "three writes returned while the output took nothing; want each to return at once", wrote)
	within(t, "the Log's writer wrote to the output", waiting)
	release()
	log.Flush()
	want := []string{"envoy.mark 1", "ses_1 2", "ses_2 3", "ses_3 4"}
	if got := sessionsAndLines(decodeLines(t, output.String())); !slices.Equal(got, want) {
		t.Fatalf("the output took %q; want %q", got, want)
	}
}

// A line the full queue has no room for is lost, and its number is a gap: while the output takes
// nothing, the queue holds the 4096 lines written after the one the writer waits to write, every
// later line is dropped with its number issued, and the first line written once the output takes
// lines again takes the number after the dropped ones.
//
//nolint:paralleltest // eventline.InstallForTest replaces the process's Log.
func TestALineTheFullQueueHasNoRoomForIsLostAsAGap(t *testing.T) {
	const queueLength, dropped = 4096, 3
	output := &heldOutput{}
	log, restore := eventline.InstallForTest(eventline.Dispatch, "replica-a", output, eventline.MarkEvery(time.Hour))
	t.Cleanup(restore)
	log.Flush()
	waiting, release := output.hold()
	t.Cleanup(release)
	wrote := make(chan struct{})
	go func() {
		defer close(wrote)
		eventline.NewSessionStart("ses_written").Write()
		<-waiting
		for i := range queueLength + dropped {
			eventline.NewSessionStart(fmt.Sprintf("ses_%d", i)).Write()
		}
	}()
	within(t, "the writes returned while the output took nothing; want each to return at once", wrote)
	release()
	log.Flush()
	eventline.NewSessionStart("ses_after").Write()
	log.Flush()
	entries := decodeLines(t, output.String())
	var numbers []float64
	sessions := map[string]float64{}
	for _, entry := range entries {
		numbers = append(numbers, number(entry, "line"))
		if session, ok := entry["session"].(string); ok {
			sessions[session] = number(entry, "line")
		}
	}
	var want []float64
	for line := 1; line <= 2+queueLength; line++ {
		want = append(want, float64(line))
	}
	want = append(want, 2+queueLength+dropped+1)
	if !slices.Equal(numbers, want) {
		t.Fatalf("the output took %d lines numbered %v ... %v; want 1 to %d, then %v after a gap of %d", len(numbers),
			numbers[:min(3, len(numbers))], numbers[max(0, len(numbers)-3):], 2+queueLength, 2+queueLength+dropped+1, dropped)
	}
	for i := queueLength; i < queueLength+dropped; i++ {
		if line, ok := sessions[fmt.Sprintf("ses_%d", i)]; ok {
			t.Errorf("the dropped line of ses_%d was written as line %v", i, line)
		}
	}
	if sessions["ses_after"] != 2+queueLength+dropped+1 {
		t.Errorf("the line written after the release is line %v; want %d, after the dropped lines' numbers", sessions["ses_after"], 2+queueLength+dropped+1)
	}
}

// A line the queue has no room for by its bytes is lost too, and its number is a gap: while the
// output takes nothing, the queue holds lines whose strings come to at most 4 MiB, about a thousand
// lines of 4,000 bytes though its 4096 entries have room for more, every later line is dropped with
// its number issued, and the first line written once the output takes lines again takes the number
// after the dropped ones.
//
//nolint:paralleltest // eventline.InstallForTest replaces the process's Log.
func TestALineTheQueueHasNoBytesForIsLostAsAGap(t *testing.T) {
	const queueBytes, sessionBytes, stampBytes, written = 4 << 20, 4000, 200, 1200
	output := &heldOutput{}
	log, restore := eventline.InstallForTest(eventline.Listener, "replica-a", output, eventline.MarkEvery(time.Hour))
	t.Cleanup(restore)
	log.Flush()
	waiting, release := output.hold()
	t.Cleanup(release)
	wrote := make(chan struct{})
	go func() {
		defer close(wrote)
		eventline.NewSessionStart("ses_written").Write()
		<-waiting
		for i := range written {
			eventline.NewSessionStart(fmt.Sprintf("ses_%04d", i) + strings.Repeat("x", sessionBytes-len("ses_0000"))).Write()
		}
	}()
	within(t, "the writes returned while the output took nothing; want each to return at once", wrote)
	release()
	log.Flush()
	eventline.NewSessionStart("ses_after").Write()
	log.Flush()
	entries := decodeLines(t, output.String())
	held := len(entries) - len([]string{"envoy.mark", "ses_written", "ses_after"})
	if held*sessionBytes > queueBytes || (held+1)*(sessionBytes+stampBytes) <= queueBytes {
		t.Fatalf("the queue held %d lines of %d bytes, want as many as fit in %d bytes", held, sessionBytes, queueBytes)
	}
	want := []string{"envoy.mark 1", "ses_written 2"}
	for i := range held {
		want = append(want, fmt.Sprintf("ses_%04d %d", i, i+3))
	}
	want = append(want, fmt.Sprintf("ses_after %d", 2+written+1))
	got := sessionsAndLines(entries)
	for i := range got {
		got[i] = strings.ReplaceAll(got[i], "x", "")
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the output took the lines %q ... %q; want %d lines in a row, then a gap of the %d dropped", got[:4], got[len(got)-2:], held+2, written-held)
	}
}

// A caller chooses how long some texts of a line are, such as the role and the session of a message
// that a listener refuses. A line and a handed record take at most the first 4 KiB of each into the
// queue, masked before the cut, so twenty of them leave every other line its place.
//
//nolint:paralleltest // eventline.InstallForTest replaces the process's Log.
func TestALongTextOfACallerTakesNoOtherLinesPlace(t *testing.T) {
	const kept, others, long = 4 << 10, 1000, 10
	planted := credentialformtest.Planteds(t)[0].Text
	head := strings.Repeat("a", kept-len(" "+credentialform.Mark)) + " "
	text := head + planted + " " + strings.Repeat("b", 4<<20)
	bounded := fmt.Sprintf("%s%s… (%d bytes)", head, credentialform.Mark, len(text))
	output := &heldOutput{}
	log, restore := eventline.InstallForTest(eventline.Listener, "replica-a", output, eventline.MarkEvery(time.Hour))
	t.Cleanup(restore)
	log.Flush()
	waiting, release := output.hold()
	t.Cleanup(release)
	eventline.NewSessionStart("ses_written").Write()
	within(t, "the Log's writer wrote to the output", waiting)
	for range long {
		eventline.NewRoleSend(eventline.ViaPublish, text, eventline.CallerOther, text).Write()
		record := slog.NewRecord(time.Now(), slog.LevelInfo, "a handed record", 0)
		record.AddAttrs(slog.Group("socket", slog.String("reason", text)))
		eventline.Hand(slog.NewJSONHandler(output, nil), record)
	}
	for i := range others {
		eventline.NewSessionStart(fmt.Sprintf("ses_%d", i)).Write()
	}
	release()
	log.Flush()
	sends, records, sessions := 0, 0, 0
	for _, entry := range decodeLines(t, output.String()) {
		socket, _ := entry["socket"].(map[string]any)
		switch {
		case entry["event"] == "envoy.role_send" && entry["role"] == bounded && entry["caller"] == bounded:
			sends++
		case socket["reason"] == bounded:
			records++
		case entry["event"] == "envoy.session_start":
			sessions++
		}
	}
	if sends != long || records != long || sessions != others+1 {
		t.Errorf("the output took %d role sends and %d handed records with their texts bounded and %d session starts; want %d, %d and %d",
			sends, records, sessions, long, long, others+1)
	}
}

// A queued line or handed record holds only the strings the queue counts against its bytes: while
// the output takes nothing, lines whose session is trimmed out of a megabyte of spaces, and handed
// records whose message, string value and group member are each trimmed out of a megabyte of its
// own, grow the heap by a few entries' worth while they wait, not by the megabytes they were cut
// from, which the queue does not count. Once the output takes them again each names its trimmed
// strings.
//
//nolint:paralleltest // eventline.InstallForTest replaces the process's Log, and the test reads the heap, which tests beside it would grow.
func TestAQueuedEntryHoldsOnlyTheStringsTheQueueCounts(t *testing.T) {
	const megabyte, written = 1 << 20, 8
	output := &heldOutput{}
	log, restore := eventline.InstallForTest(eventline.Listener, "replica-a", output, eventline.MarkEvery(time.Hour))
	t.Cleanup(restore)
	log.Flush()
	waiting, release := output.hold()
	t.Cleanup(release)
	eventline.NewSessionStart("ses_written").Write()
	within(t, "the Log's writer wrote to the output", waiting)
	heap := func() int64 {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return int64(stats.HeapAlloc)
	}
	trimmed := func(name string, i int) string {
		return strings.TrimSpace(fmt.Sprintf("%s_%02d", name, i) + strings.Repeat(" ", megabyte))
	}
	before := heap()
	for i := range written {
		eventline.NewSessionStart(trimmed("ses", i)).Write()
	}
	if grown := heap() - before; grown > megabyte {
		t.Fatalf("while %d lines wait in the queue the heap grew %d bytes, want a few lines' worth, under %d", written, grown, megabyte)
	}
	before = heap()
	for i := range written {
		record := slog.NewRecord(time.Now(), slog.LevelInfo, trimmed("record", i), 0)
		record.AddAttrs(slog.String("session_id", trimmed("handed", i)), slog.Group("socket", slog.String("reason", trimmed("reason", i))))
		eventline.Hand(slog.NewJSONHandler(output, nil), record)
	}
	if grown := heap() - before; grown > megabyte {
		t.Fatalf("while %d handed records wait in the queue the heap grew %d bytes, want a few records' worth, under %d", written, grown, megabyte)
	}
	release()
	log.Flush()
	entries := decodeLines(t, output.String())
	want := []string{"envoy.mark 1", "ses_written 2"}
	for i := range written {
		want = append(want, fmt.Sprintf("ses_%02d %d", i, i+3))
	}
	if got := sessionsAndLines(entries[:min(len(entries), len(want))]); !slices.Equal(got, want) {
		t.Fatalf("the output took the lines %q; want %q", got, want)
	}
	var handed []string
	for _, entry := range entries[min(len(entries), len(want)):] {
		socket, _ := entry["socket"].(map[string]any)
		handed = append(handed, fmt.Sprintf("%v %v %v", entry["msg"], entry["session_id"], socket["reason"]))
	}
	var wantHanded []string
	for i := range written {
		wantHanded = append(wantHanded, fmt.Sprintf("record_%02d handed_%02d reason_%02d", i, i, i))
	}
	if !slices.Equal(handed, wantHanded) {
		t.Fatalf("after the lines the output took the records %q; want %q", handed, wantHanded)
	}
}

// A stop writes what was queued before it: it waits for an output that takes lines again, and it
// waits no longer than 5 seconds for one that takes nothing. A line written after it is still
// written, in its turn, since a program can write one between its stop and its exit.
//
//nolint:paralleltest // eventline.InstallForTest replaces the process's Log.
func TestAStopWritesWhatWasQueuedWithinItsBound(t *testing.T) {
	t.Run("an output that takes lines again", func(t *testing.T) {
		output := &heldOutput{}
		log, restore := eventline.InstallForTest(eventline.Daemon, "replica-a", output, eventline.MarkEvery(time.Hour))
		t.Cleanup(restore)
		log.Flush()
		waiting, release := output.hold()
		t.Cleanup(release)
		for i := range 100 {
			eventline.NewSessionStart(fmt.Sprintf("ses_%d", i)).Write()
		}
		within(t, "the Log's writer wrote to the output", waiting)
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			eventline.Stop()
		}()
		select {
		case <-stopped:
			t.Fatal("the stop returned while the output held the first queued line; want it to wait")
		case <-time.After(50 * time.Millisecond):
		}
		release()
		within(t, "the stop returned", stopped)
		entries := decodeLines(t, output.String())
		if len(entries) != 101 || number(entries[100], "line") != 101 || entries[100]["session"] != "ses_99" {
			t.Fatalf("after the stop the output holds %d lines, the last %v; want the mark and the 100 queued lines, ses_99 at 101", len(entries), entries[len(entries)-1])
		}
		eventline.NewSessionStart("ses_after_stop").Write()
		log.Flush()
		if after := decodeLines(t, output.String()); len(after) != 102 || after[101]["session"] != "ses_after_stop" || number(after[101], "line") != 102 {
			t.Errorf("after a line written after the stop the output holds %v; want that line as line 102", after[100:])
		}
	})
	t.Run("an output that takes nothing", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			output := &heldOutput{}
			log, restore := eventline.InstallForTest(eventline.Daemon, "replica-a", output, eventline.MarkEvery(time.Hour))
			defer restore()
			log.Flush()
			waiting, release := output.hold()
			defer release()
			eventline.NewSessionStart("ses_held").Write()
			<-waiting
			began := time.Now()
			eventline.Stop()
			if waited := time.Since(began); waited != 5*time.Second {
				t.Errorf("the stop waited %v for an output that took nothing; want 5s", waited)
			}
		})
	})
}

// A stop by a deadline waits for the queued lines until that deadline at the latest, however long
// the output takes nothing, and not at all once it has passed; called again, it waits again by its
// own deadline. A mark that waits on the program's count of roles held does not hold it past its
// deadline either, the first mark, which the registration of that count writes, among them. With
// no Log installed it waits for nothing.
//
//nolint:paralleltest // eventline.InstallForTest replaces the process's Log.
func TestAStopByADeadlineWaitsNoLaterThanIt(t *testing.T) {
	t.Run("an output that takes nothing", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			output := &heldOutput{}
			log, restore := eventline.InstallForTest(eventline.Daemon, "replica-a", output, eventline.MarkEvery(time.Hour))
			defer restore()
			log.Flush()
			waiting, release := output.hold()
			defer release()
			eventline.NewSessionStart("ses_held").Write()
			<-waiting
			for _, by := range []time.Duration{2 * time.Second, time.Second, 0, -time.Second} {
				began := time.Now()
				eventline.StopBy(began.Add(by))
				if waited, want := time.Since(began), max(by, 0); waited != want {
					t.Errorf("a stop by %v from now waited %v for an output that took nothing; want %v", by, waited, want)
				}
			}
		})
	})
	t.Run("a mark waiting on the roles held", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			_, restore := eventline.InstallForTest(eventline.Listener, "replica-a", io.Discard, eventline.MarkEvery(time.Minute), eventline.AwaitRolesHeld())
			defer restore()
			counting, answer := make(chan struct{}), make(chan struct{})
			calls := 0
			eventline.RegisterRolesHeld(func() int {
				if calls++; calls == 2 {
					close(counting)
					<-answer
				}
				return 1
			})
			<-counting
			began := time.Now()
			eventline.StopBy(began.Add(time.Second))
			if waited := time.Since(began); waited != time.Second {
				t.Errorf("a stop by 1s from now waited %v for a mark waiting on the roles held; want 1s", waited)
			}
			close(answer)
		})
	})
	t.Run("the first mark waiting on the roles held", func(t *testing.T) {
		_, restore := eventline.InstallForTest(eventline.Listener, "replica-a", io.Discard, eventline.MarkEvery(time.Hour), eventline.AwaitRolesHeld())
		t.Cleanup(restore)
		counting, answer := make(chan struct{}), make(chan struct{})
		t.Cleanup(func() { close(answer) })
		go eventline.RegisterRolesHeld(func() int {
			close(counting)
			<-answer
			return 1
		})
		within(t, "the first mark asked for the roles held", counting)
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			eventline.StopBy(time.Now().Add(100 * time.Millisecond))
		}()
		within(t, "a stop by 100ms from now returned while the first mark waited on the roles held", stopped)
	})
	t.Run("no Log", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			began := time.Now()
			eventline.StopBy(began.Add(time.Hour))
			if waited := time.Since(began); waited != 0 {
				t.Errorf("with no Log installed a stop by an hour from now waited %v; want nothing", waited)
			}
		})
	})
}

// A Log installed for a test ends once its output takes lines again, though its restore found the
// queue full and gave up waiting after 5 seconds: the end waits for room in the queue behind every
// queued line, so the writer writes those lines and ends. synctest.Test fails where it is left
// waiting.
//
//nolint:paralleltest // eventline.InstallForTest replaces the process's Log.
func TestARestoreThatFindsTheQueueFullStillEndsTheWriter(t *testing.T) {
	const queueLength = 4096
	synctest.Test(t, func(t *testing.T) {
		output := &heldOutput{}
		log, restore := eventline.InstallForTest(eventline.Dispatch, "replica-a", output, eventline.MarkEvery(time.Hour))
		log.Flush()
		waiting, release := output.hold()
		eventline.NewSessionStart("ses_written").Write()
		<-waiting
		for i := range queueLength {
			eventline.NewSessionStart(fmt.Sprintf("ses_%d", i)).Write()
		}
		began := time.Now()
		restore()
		if waited := time.Since(began); waited != 5*time.Second {
			t.Errorf("the restore waited %v for an output that took nothing; want 5s", waited)
		}
		release()
		synctest.Wait()
		entries := decodeLines(t, output.String())
		if last := fmt.Sprintf("ses_%d", queueLength-1); len(entries) != 2+queueLength || entries[len(entries)-1]["session"] != last {
			t.Fatalf("once the output took lines again it held %d lines, the last %v; want the mark, ses_written and the %d queued, %s last",
				len(entries), entries[len(entries)-1], queueLength, last)
		}
	})
}

// A record handed to the Log waits for no output either: the Log's writer writes it through the
// record's own handler, in its turn after the lines written before it. Before a Log is installed,
// the handler writes it at once.
//
//nolint:paralleltest // eventline.InstallForTest replaces the process's Log.
func TestARecordHandedToTheLogWaitsForNoOutput(t *testing.T) {
	record := func(seq int) slog.Record {
		r := slog.NewRecord(time.Now(), slog.LevelInfo, "a handed record", 0)
		r.AddAttrs(slog.Int("record_seq", seq))
		return r
	}
	t.Run("before a Log", func(t *testing.T) {
		var text bytes.Buffer
		eventline.Hand(slog.NewJSONHandler(&text, nil), record(1))
		if !strings.Contains(text.String(), `"record_seq":1`) {
			t.Fatalf("the handler wrote %q; want the record at once", text.String())
		}
	})
	t.Run("with a Log whose output takes nothing", func(t *testing.T) {
		output := &heldOutput{}
		log, restore := eventline.InstallForTest(eventline.Listener, "replica-a", output, eventline.AwaitRolesHeld())
		t.Cleanup(restore)
		waiting, release := output.hold()
		t.Cleanup(release)
		handed := make(chan struct{})
		go func() {
			defer close(handed)
			eventline.NewSessionStart("ses_before").Write()
			eventline.Hand(slog.NewJSONHandler(output, nil), record(7))
		}()
		within(t, "the write and the hand returned while the output took nothing; want each to return at once", handed)
		within(t, "the Log's writer wrote to the output", waiting)
		release()
		log.Flush()
		entries := decodeLines(t, output.String())
		if len(entries) != 2 || entries[0]["session"] != "ses_before" || entries[1]["msg"] != "a handed record" || entries[1]["record_seq"] != 7.0 {
			t.Fatalf("the output took %v; want the line, then the handed record", entries)
		}
	})
}

// A Log whose start sets no interval marks every 60 seconds: at its start, and next 60 seconds
// later, not a moment before.
//
//nolint:paralleltest // eventline.InstallForTest replaces the process's Log.
func TestALogMarksEvery60SecondsUnlessItsStartSetsAnInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		output := &heldOutput{}
		log, restore := eventline.InstallForTest(eventline.Daemon, "replica-a", output)
		defer restore()
		written := func() int {
			synctest.Wait()
			log.Flush()
			return len(marks(decodeLines(t, output.String())))
		}
		if got := written(); got != 1 {
			t.Fatalf("at its start the Log wrote %d marks; want 1", got)
		}
		time.Sleep(60*time.Second - time.Nanosecond)
		if got := written(); got != 1 {
			t.Fatalf("a nanosecond before 60 seconds the Log has written %d marks; want only its first", got)
		}
		time.Sleep(time.Nanosecond)
		if got := written(); got != 2 {
			t.Fatalf("at 60 seconds the Log has written %d marks; want its second", got)
		}
	})
}
