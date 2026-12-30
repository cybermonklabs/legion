package accesslog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type scriptedOutput struct {
	gate    chan struct{}
	opened  sync.Once
	entered chan struct{}

	mu     sync.Mutex
	writes []string
	fails  int
}

func newScriptedOutput(held bool) *scriptedOutput {
	output := &scriptedOutput{gate: make(chan struct{}), entered: make(chan struct{}, 4096)}
	if !held {
		output.open()
	}
	return output
}

func (o *scriptedOutput) open() { o.opened.Do(func() { close(o.gate) }) }

func (o *scriptedOutput) Write(p []byte) (int, error) {
	o.entered <- struct{}{}
	<-o.gate
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.fails > 0 {
		o.fails--
		return 0, errors.New("the output failed")
	}
	o.writes = append(o.writes, string(p))
	return len(p), nil
}

func (o *scriptedOutput) got() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.writes)
}

func (o *scriptedOutput) held(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "a Write to reach the output", o.entered)
}

type outcomeCounts struct{ written, dropped, failed, abandoned int64 }

type linesRig struct {
	registry *metrics.Registry
	output   *scriptedOutput
	lines    *Lines
}

func newLinesRig(t *testing.T, held bool, maxLines, maxBytes int) *linesRig {
	t.Helper()
	rig := &linesRig{registry: metrics.New(), output: newScriptedOutput(held)}
	rig.lines = NewLines(rig.output, rig.registry, maxLines, maxBytes)
	t.Cleanup(func() {
		rig.output.open()
		rig.lines.Close(time.Minute)
	})
	return rig
}

func (r *linesRig) outcomes(t *testing.T) outcomeCounts {
	t.Helper()
	var counts outcomeCounts
	served := 0
	prefix := LinesMetric + `{kind="request",outcome="`
	text := string(r.registry.Text(LinesMetric))
	for line := range strings.SplitSeq(text, "\n") {
		name, value, ok := strings.Cut(line, " ")
		if !ok || !strings.HasPrefix(name, prefix) {
			continue
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("the series line %q: %v", line, err)
		}
		served++
		switch outcome := strings.TrimSuffix(strings.TrimPrefix(name, prefix), `"}`); outcome {
		case LineWritten:
			counts.written = n
		case LineDropped:
			counts.dropped = n
		case LineFailed:
			counts.failed = n
		case LineAbandoned:
			counts.abandoned = n
		default:
			t.Fatalf("the series line %q has an outcome no row names", line)
		}
	}
	if served != 4 {
		t.Fatalf("the registry serves %d series of %s, want the four outcomes:\n%s", served, LinesMetric, text)
	}
	return counts
}

func (r *linesRig) want(t *testing.T, want outcomeCounts) {
	t.Helper()
	if got := r.outcomes(t); got != want {
		t.Fatalf("%s = %+v, want %+v", LinesMetric, got, want)
	}
}

func (r *linesRig) close(t *testing.T) {
	t.Helper()
	testwait.Returns(t, "Close to return", func() { r.lines.Close(time.Minute) })
}

func numbered(n int) string { return fmt.Sprintf("{\"n\":%d}\n", n) }

func (r *linesRig) offer(from, to int) {
	for n := from; n <= to; n++ {
		_, _ = r.lines.Writer(RequestLine).Write([]byte(numbered(n)))
	}
}

func wantLines(t *testing.T, got []string, from, to int) {
	t.Helper()
	got = withoutDropWarnings(got)
	var want []string
	for n := from; n <= to; n++ {
		want = append(want, numbered(n))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the output was given %q, want %q", got, want)
	}
}

func TestLinesWritesEachLineWhole(t *testing.T) {
	rig := newLinesRig(t, false, 16, 1<<20)
	buffer := make([]byte, 0, 64)
	for n := 1; n <= 3; n++ {
		buffer = append(buffer[:0], numbered(n)...)
		if written, err := rig.lines.Writer(RequestLine).Write(buffer); written != len(buffer) || err != nil {
			t.Fatalf("Write = %d, %v, want %d, nil", written, err, len(buffer))
		}
		clear(buffer)
	}
	rig.close(t)
	wantLines(t, rig.output.got(), 1, 3)
	rig.want(t, outcomeCounts{written: 3})
}

func TestLinesNeverBlocksItsCaller(t *testing.T) {
	rig := newLinesRig(t, true, 8, 1<<20)
	testwait.Returns(t, "Write to return with the output blocked", func() { _, _ = rig.lines.Writer(RequestLine).Write([]byte(numbered(1))) })
	rig.output.held(t)
	testwait.Returns(t, "Write to return with a line in the blocked output", func() { _, _ = rig.lines.Writer(RequestLine).Write([]byte(numbered(2))) })
	rig.want(t, outcomeCounts{})
}

func TestLinesDropsALineWhenTheQueueIsFull(t *testing.T) {
	rig := newLinesRig(t, true, 3, 1<<20)
	rig.offer(1, 1)
	rig.output.held(t)
	rig.offer(2, 4)
	rig.want(t, outcomeCounts{})
	rig.offer(5, 5)
	rig.want(t, outcomeCounts{dropped: 1})
	rig.output.open()
	rig.close(t)
	wantLines(t, rig.output.got(), 1, 4)
	rig.want(t, outcomeCounts{written: 4, dropped: 1})
}

func TestLinesDropsALinePastItsByteBound(t *testing.T) {
	rig := newLinesRig(t, true, 100, 8)
	for _, queued := range []string{"aaa\n", "bbb\n", "ccc\n"} {
		_, _ = rig.lines.Writer(RequestLine).Write([]byte(queued))
		if queued == "aaa\n" {
			rig.output.held(t)
		}
	}
	rig.want(t, outcomeCounts{})
	_, _ = rig.lines.Writer(RequestLine).Write([]byte("ddd\n"))
	rig.want(t, outcomeCounts{dropped: 1})
	rig.output.open()
	rig.close(t)
	if got := withoutDropWarnings(rig.output.got()); !slices.Equal(got, []string{"aaa\n", "bbb\n", "ccc\n"}) {
		t.Fatalf("the output was given %q, want the three lines that fit", got)
	}
	rig.want(t, outcomeCounts{written: 3, dropped: 1})

	whole := newLinesRig(t, false, 100, 8)
	_, _ = whole.lines.Writer(RequestLine).Write([]byte("123456789\n"))
	whole.want(t, outcomeCounts{dropped: 1})
	_, _ = whole.lines.Writer(RequestLine).Write([]byte("1234567\n"))
	whole.close(t)
	if got := withoutDropWarnings(whole.output.got()); !slices.Equal(got, []string{"1234567\n"}) {
		t.Fatalf("the output was given %q, want the line of 8 bytes alone", got)
	}
}

func TestLinesCountsEveryLineOffered(t *testing.T) {
	rig := newLinesRig(t, true, 4, 1<<20)
	rig.want(t, outcomeCounts{})
	rig.offer(1, 1)
	rig.output.held(t)
	rig.offer(2, 20)
	rig.want(t, outcomeCounts{dropped: 15})
	rig.output.open()
	rig.close(t)
	counts := rig.outcomes(t)
	if counts.written+counts.dropped != 20 || counts != (outcomeCounts{written: 5, dropped: 15}) {
		t.Fatalf("%s = %+v, want 5 written and 15 dropped of the 20 offered", LinesMetric, counts)
	}
	wantLines(t, rig.output.got(), 1, 5)
}

func TestLinesCountsAFailedWrite(t *testing.T) {
	rig := newLinesRig(t, false, 8, 1<<20)
	rig.output.fails = 1
	rig.offer(1, 2)
	rig.close(t)
	wantLines(t, rig.output.got(), 2, 2)
	rig.want(t, outcomeCounts{written: 1, failed: 1})
}

func TestLinesDrainsOnClose(t *testing.T) {
	rig := newLinesRig(t, true, 8, 1<<20)
	rig.offer(1, 1)
	rig.output.held(t)
	rig.offer(2, 5)
	rig.output.open()
	rig.close(t)
	wantLines(t, rig.output.got(), 1, 5)
	rig.want(t, outcomeCounts{written: 5})
	rig.offer(6, 6)
	rig.want(t, outcomeCounts{written: 5, dropped: 1})
	wantLines(t, rig.output.got(), 1, 5)
}

func TestLinesAbandonsWhatItCannotDrain(t *testing.T) {
	warned := &lockedBuffer{}
	logtest.SetDefault(t, slog.NewTextHandler(warned, nil))
	rig := newLinesRig(t, true, 8, 1<<20)
	rig.offer(1, 1)
	rig.output.held(t)
	rig.offer(2, 4)
	testwait.Returns(t, "Close to return at its bound", func() { rig.lines.Close(50 * time.Millisecond) })
	rig.want(t, outcomeCounts{abandoned: 4})
	logtest.AwaitLogged(t, warned, "the WARN line that names the abandoned lines", "level=WARN", abandonedMessage, "lines=4")
	rig.output.open()
	testwait.Receive(t, "the writer to end", rig.lines.stopped)
	rig.want(t, outcomeCounts{abandoned: 4})
	wantLines(t, rig.output.got(), 1, 1)
}

func TestLinesCloseReturnsWhileTheDefaultLoggerIsBlocked(t *testing.T) {
	rig := newLinesRig(t, true, 8, 1<<20)
	logtest.SetDefault(t, slog.NewTextHandler(rig.output, nil))
	rig.offer(1, 1)
	rig.output.held(t)
	rig.offer(2, 3)
	testwait.Returns(t, "Close to return while the default logger is blocked", func() { rig.lines.Close(50 * time.Millisecond) })
	rig.want(t, outcomeCounts{abandoned: 3})
	rig.output.held(t)
	rig.output.open()
	testwait.Receive(t, "the writer to end", rig.lines.stopped)
	rig.want(t, outcomeCounts{abandoned: 3})
}

func TestLinesAbandonsTheLineInWrite(t *testing.T) {
	rig := newLinesRig(t, true, 8, 1<<20)
	rig.offer(1, 1)
	rig.output.held(t)
	testwait.Returns(t, "Close to return at its bound", func() { rig.lines.Close(50 * time.Millisecond) })
	rig.want(t, outcomeCounts{abandoned: 1})
	rig.output.open()
	testwait.Receive(t, "the writer to end", rig.lines.stopped)
	rig.want(t, outcomeCounts{abandoned: 1})
	wantLines(t, rig.output.got(), 1, 1)
}

func TestLinesAccountsForCompletionAtTheDrainBoundary(t *testing.T) {
	for _, outcome := range []string{LineWritten, LineFailed} {
		t.Run(outcome, func(t *testing.T) {
			rig := newLinesRig(t, true, 2, 1<<20)
			if outcome == LineFailed {
				rig.output.fails = 1
			}
			rig.offer(1, 1)
			rig.output.held(t)
			rig.offer(2, 4)
			rig.want(t, outcomeCounts{dropped: 1})

			rig.output.open()
			rig.lines.Close(0)
			counts := rig.outcomes(t)
			if counts.written+counts.dropped+counts.failed+counts.abandoned != 4 {
				t.Fatalf("%s = %+v after Close, want exactly one outcome for each of the four offered lines", LinesMetric, counts)
			}
			testwait.Receive(t, "the writer to end without counting a completed line again", rig.lines.stopped)
			rig.want(t, counts)
			rig.offer(5, 5)
			counts.dropped++
			rig.want(t, counts)
		})
	}
}

func TestLinesKeepsEachLineWhole(t *testing.T) {
	const each = 500
	rig := newLinesRig(t, false, 2*each, 8<<20)
	offered := map[string]bool{}
	var group sync.WaitGroup
	for writer := range 2 {
		var lines []string
		for n := range each {
			lines = append(lines, fmt.Sprintf("{\"writer\":%d,\"n\":%d,\"pad\":%q}\n", writer, n, strings.Repeat("x", 200)))
			offered[lines[n]] = true
		}
		group.Go(func() {
			for _, line := range lines {
				_, _ = rig.lines.Writer(RequestLine).Write([]byte(line))
			}
		})
	}
	group.Wait()
	rig.close(t)
	seen := map[string]bool{}
	for _, got := range rig.output.got() {
		if !offered[got] || seen[got] {
			t.Fatalf("the output was given %q, which is no line offered, or one given twice", got)
		}
		seen[got] = true
	}
	if len(seen) != 2*each {
		t.Fatalf("the output was given %d lines, want %d", len(seen), 2*each)
	}
	rig.want(t, outcomeCounts{written: 2 * each})
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestLinesAllocatesNoBufferPerLine(t *testing.T) {
	written := make(chan struct{}, 1)
	lines := NewLines(writerFunc(func(p []byte) (int, error) {
		written <- struct{}{}
		return len(p), nil
	}), nil, 8, 1<<20)
	t.Cleanup(func() { lines.Close(time.Minute) })
	line := []byte(strings.Repeat("x", 512) + "\n")
	allocs := testing.AllocsPerRun(200, func() {
		_, _ = lines.Writer(RequestLine).Write(line)
		<-written
	})
	if allocs != 0 {
		t.Fatalf("queueing a line allocated %v times, want 0", allocs)
	}
}

func TestABlockedLogPipeDelaysNoRequest(t *testing.T) {
	const requests, queue = 1000, 64
	rig := newLinesRig(t, true, queue, 8<<20)
	t.Cleanup(SetOutput(rig.lines.Writer(RequestLine)))
	server := httptest.NewServer(Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}), nil))
	t.Cleanup(server.Close)
	slowest := time.Duration(0)
	for n := range requests {
		started := time.Now()
		response, err := server.Client().Get(server.URL + "/r")
		if err != nil {
			t.Fatalf("request %d: %v", n+1, err)
		}
		_ = response.Body.Close()
		slowest = max(slowest, time.Since(started))
		if n == 0 {
			rig.output.held(t)
		}
	}
	if slowest > time.Second {
		t.Errorf("the slowest of %d requests took %s with the log pipe blocked, want each within a second", requests, slowest)
	}
	rig.want(t, outcomeCounts{dropped: requests - queue - 1})
	rig.output.open()
	rig.close(t)
	rig.want(t, outcomeCounts{written: queue + 1, dropped: requests - queue - 1})
	if got := withoutDropWarnings(rig.output.got()); len(got) != queue+1 || len(accesslogtest.Lines(strings.Join(got, ""))) != queue+1 {
		t.Fatalf("the output was given %d writes, want the %d request lines of the held line and the queue", len(got), queue+1)
	}
}

func TestAMemberLineIsOneJSONObjectThroughTheWriter(t *testing.T) {
	rig := newLinesRig(t, true, 8, 1<<20)
	logtest.SetDefault(t, slog.NewTextHandler(rig.output, nil))
	t.Cleanup(SetOutput(rig.lines.Writer(RequestLine)))
	handler := Handler("/api/v2/reference-reads", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Note(r.Context(), KindToken, "alice@example.com")
		Note(r.Context(), KindSession, "session-of-the-reads")
		Member(r, "/api/v1/comments/{id}", "/api/v1/comments/busy", http.StatusServiceUnavailable, 4*time.Millisecond, 10)
		_, _ = w.Write([]byte("{}"))
	}), nil)
	request := httptest.NewRequest(http.MethodGet, "/api/v2/reference-reads", nil)
	request.Header.Set("User-Agent", "reference-reads/1")
	testwait.Returns(t, "the request to end with stderr blocked", func() { handler.ServeHTTP(httptest.NewRecorder(), request) })
	rig.output.open()
	rig.close(t)
	writes := rig.output.got()
	for _, write := range writes {
		if !strings.HasSuffix(write, "}\n") || !json.Valid([]byte(write)) {
			t.Errorf("stderr was given %q, want each write one JSON object and its newline", write)
		}
	}
	rig.want(t, outcomeCounts{written: 2})
	got := accesslogtest.Lines(strings.Join(writes, ""))
	if len(got) != 2 {
		t.Fatalf("stderr was given %d request lines, want the member's and the request's: %q", len(got), writes)
	}
	member, own := got[0], got[1]
	carries(t, member, "severity=INFO", "method=GET", "route=/api/v1/comments/{id}", "path=/api/v1/comments/busy",
		"caller_kind=session", "caller=session-of-the-reads", "user_agent=reference-reads/1", "status=503",
		"elapsed_ms=4", "bytes=10", "member_of=/api/v2/reference-reads", "credential=token:alice@example.com")
	want := []string{"time", "severity", "message", "method", "route", "path", "caller_kind", "caller", "host",
		"address", "peer", "user_agent", "status", "elapsed_ms", "bytes", "commit", "member_of", "credential"}
	if keys := memberOrder(t, member); !slices.Equal(keys, want) {
		t.Errorf("the member's line has the members %v, want %v: %s", keys, want, member)
	}
	carries(t, own, "route=/api/v2/reference-reads", "status=200", "member_of=")
}

func TestTheLineKeepsItsCompletionTime(t *testing.T) {
	rig := newLinesRig(t, true, 8, 1<<20)
	t.Cleanup(SetOutput(rig.lines.Writer(RequestLine)))
	requests := clocktest.New(time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC))
	before := time.Now()
	HandlerOn("/r", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests.Advance(30 * time.Millisecond)
	}), requests, nil, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
	after := time.Now()
	rig.output.held(t)
	testwait.Span(t, 200*time.Millisecond, "the line's time is stamped when the request ends, so no state a wait reads tells that from a stamp made at the write: only a write later than the request does")
	released := time.Now()
	rig.output.open()
	rig.close(t)
	got := accesslogtest.Lines(strings.Join(rig.output.got(), ""))
	if len(got) != 1 {
		t.Fatalf("the output was given %d request lines, want 1", len(got))
	}
	at, err := time.Parse(time.RFC3339Nano, accesslogtest.Field(got[0], "time"))
	if err != nil {
		t.Fatalf("time: %v", err)
	}
	if at.Before(before) || at.After(after) {
		t.Errorf("the line's time = %s, want the request's, between %s and %s", at.Format(time.RFC3339Nano), before.UTC().Format(time.RFC3339Nano), after.UTC().Format(time.RFC3339Nano))
	}
	if late := released.Sub(at); late < 200*time.Millisecond {
		t.Errorf("the line's time is %s before the write, want at least 200ms: the request's end, not the write's", late)
	}
	carries(t, got[0], "elapsed_ms=30")
}

func withoutDropWarnings(lines []string) []string {
	return slices.DeleteFunc(lines, func(line string) bool {
		return accesslogtest.Field(strings.TrimSpace(line), "msg") == droppedMessage
	})
}

func lineSamples(t *testing.T, registry *metrics.Registry, want map[string]int) {
	t.Helper()
	text := string(registry.Text(LinesMetric))
	for labels, count := range want {
		sample := LinesMetric + labels + " " + strconv.Itoa(count) + "\n"
		if !strings.Contains(text, sample) {
			t.Errorf("metrics has no %s; got:\n%s", strings.TrimSpace(sample), text)
		}
	}
}

func TestLinesDeclaresEveryKindAndOutcomeBeforeTheFirstLine(t *testing.T) {
	rig := newLinesRig(t, true, 2, 4096)
	lineSamples(t, rig.registry, map[string]int{
		`{kind="request",outcome="written"}`:   0,
		`{kind="request",outcome="dropped"}`:   0,
		`{kind="request",outcome="failed"}`:    0,
		`{kind="request",outcome="abandoned"}`: 0,
		`{kind="error",outcome="written"}`:     0,
		`{kind="error",outcome="dropped"}`:     0,
		`{kind="error",outcome="failed"}`:      0,
		`{kind="error",outcome="abandoned"}`:   0,

		`{kind="search_write",outcome="written"}`:   0,
		`{kind="search_write",outcome="dropped"}`:   0,
		`{kind="search_write",outcome="failed"}`:    0,
		`{kind="search_write",outcome="abandoned"}`: 0,
	})
}

func TestLinesCountsDropsAndAbandonmentByTheKindOffered(t *testing.T) {
	rig := newLinesRig(t, true, 2, 4096)
	request, errors := rig.lines.Writer(RequestLine), rig.lines.Writer(ErrorLine)
	_, _ = io.WriteString(request, "first\n")
	rig.output.held(t)
	_, _ = io.WriteString(errors, "queued error\n")
	_, _ = io.WriteString(request, "queued request\n")
	for range 3 {
		_, _ = io.WriteString(errors, "dropped error\n")
	}
	_, _ = io.WriteString(request, "dropped request\n")
	rig.lines.Close(10 * time.Millisecond)
	lineSamples(t, rig.registry, map[string]int{
		`{kind="request",outcome="dropped"}`:   1,
		`{kind="error",outcome="dropped"}`:     3,
		`{kind="request",outcome="abandoned"}`: 2,
		`{kind="error",outcome="abandoned"}`:   1,
	})
	rig.output.open()
	testwait.Receive(t, "the abandoned writer to stop", rig.lines.stopped)
	_, _ = io.WriteString(errors, "after close\n")
	lineSamples(t, rig.registry, map[string]int{`{kind="error",outcome="dropped"}`: 4})
}

func TestLinesWritesTheDropWarningBeforeAnyQueuedLine(t *testing.T) {
	entered := make(chan string, 8)
	release := make(chan struct{}, 8)
	registry := metrics.New()
	lines := NewLines(writerFunc(func(p []byte) (int, error) {
		entered <- string(p)
		<-release
		return len(p), nil
	}), registry, 2, 4096)
	t.Cleanup(func() {
		close(release)
		lines.Close(time.Second)
	})
	requests, errors, writes := lines.Writer(RequestLine), lines.Writer(ErrorLine), lines.Writer(SearchWriteLine)
	_, _ = io.WriteString(requests, "first\n")
	if got := testwait.Receive(t, "the first line to block", entered); got != "first\n" {
		t.Fatal(got)
	}
	_, _ = io.WriteString(errors, "second\n")
	_, _ = io.WriteString(requests, "third\n")
	_, _ = io.WriteString(requests, "dropped request\n")
	for range 2 {
		_, _ = io.WriteString(errors, "dropped error\n")
	}
	for range 3 {
		_, _ = io.WriteString(writes, "dropped searchable write\n")
	}
	release <- struct{}{}
	warn := testwait.Receive(t, "the warning after the blocked line", entered)
	if !strings.Contains(warn, `level=WARN msg="dispatch: access lines dropped" request=1 error=2 search_write=3`+"\n") {
		t.Fatalf("the first line after output resumes = %q, want the text WARN with each kind's drop count", warn)
	}
	release <- struct{}{}
	if got := testwait.Receive(t, "the first queued line", entered); got != "second\n" {
		t.Fatalf("the first queued line = %q, want second", got)
	}
	_, _ = io.WriteString(errors, "fourth\n")
	_, _ = io.WriteString(requests, "new dropped request\n")
	release <- struct{}{}
	warn = testwait.Receive(t, "the next warning", entered)
	if !strings.Contains(warn, `level=WARN msg="dispatch: access lines dropped" request=1 error=0 search_write=0`+"\n") {
		t.Fatalf("the next warning = %q, want only drops since the first warning", warn)
	}
	_, _ = io.WriteString(requests, "dropped while the warning is written\n")
	for _, want := range []string{"third\n", `level=WARN msg="dispatch: access lines dropped" request=1 error=0 search_write=0` + "\n", "fourth\n"} {
		release <- struct{}{}
		if got := testwait.Receive(t, "the next line", entered); !strings.HasSuffix(got, want) {
			t.Fatalf("the next line = %q, want %q: one queued line goes between two warnings", got, want)
		}
	}
	release <- struct{}{}
	lines.Close(time.Second)
	lineSamples(t, registry, map[string]int{
		`{kind="request",outcome="written"}`: 2,
		`{kind="error",outcome="written"}`:   2,
		`{kind="request",outcome="dropped"}`: 3,
		`{kind="error",outcome="dropped"}`:   2,

		`{kind="search_write",outcome="dropped"}`: 3,
	})
}

func TestLinesReportsAgainTheDropsOfAWarningTheOutputRefused(t *testing.T) {
	entered, release := make(chan string, 8), make(chan error, 8)
	lines := NewLines(writerFunc(func(p []byte) (int, error) {
		entered <- string(p)
		if err := <-release; err != nil {
			return 0, err
		}
		return len(p), nil
	}), nil, 1, 4096)
	t.Cleanup(func() {
		close(release)
		lines.Close(time.Second)
	})
	requests := lines.Writer(RequestLine)
	_, _ = io.WriteString(requests, "first\n")
	testwait.Receive(t, "the first line to block", entered)
	_, _ = io.WriteString(requests, "second\n")
	_, _ = io.WriteString(requests, "dropped\n")
	const warning = `level=WARN msg="dispatch: access lines dropped" request=1 error=0 search_write=0` + "\n"
	for _, next := range []struct {
		answer error
		want   string
	}{{nil, warning}, {errors.New("the output refused the warning"), "second\n"}, {nil, warning}} {
		release <- next.answer
		if got := testwait.Receive(t, "the next line", entered); !strings.HasSuffix(got, next.want) {
			t.Fatalf("the next line = %q, want %q", got, next.want)
		}
	}
}
