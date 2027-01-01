package accesslog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	outcomes := NewLineCounter(rig.registry, LinesMetric, "Access lines")
	rig.lines = NewLines(rig.output, accessWarner(rig.output), outcomes, maxLines, maxBytes)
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
	prefix := LinesMetric + `{outcome="`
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
		_, _ = r.lines.Write([]byte(numbered(n)))
	}
}

func numberedLines(from, to int) []string {
	var lines []string
	for n := from; n <= to; n++ {
		lines = append(lines, numbered(n))
	}
	return lines
}

func wantLines(t *testing.T, got []string, from, to int) {
	t.Helper()
	wantWrites(t, got, numberedLines(from, to)...)
}

func wantWrites(t *testing.T, got []string, want ...string) {
	t.Helper()
	for i := range got {
		got[i] = untimed(got[i])
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the output was given %q, want %q", got, want)
	}
}

var lineTime = regexp.MustCompile(`^(?:\{"time":"[^"]*",|time=\S+ )`)

func untimed(line string) string { return lineTime.ReplaceAllString(line, "") }

func accessWarner(out io.Writer) slog.Handler {
	return logging.NewCloudHandler(out).WithAttrs([]slog.Attr{slog.String("queue", "access")})
}

func accessWarn(dropped int) string {
	return fmt.Sprintf(`"severity":"WARNING","message":"dispatch: a full queue dropped log writes","queue":"access","dropped":%d}`+"\n", dropped)
}

func diagnosticWarner(out io.Writer) slog.Handler {
	return slog.NewTextHandler(out, nil).WithAttrs([]slog.Attr{slog.String("queue", "diagnostic")})
}

func diagnosticWarn(dropped int) string {
	return fmt.Sprintf(`level=WARN msg="dispatch: a full queue dropped log writes" queue=diagnostic dropped=%d`+"\n", dropped)
}

// Each line is written to the output whole and in one Write, as its caller gave it, though the
// caller reuses its buffer at once, as slog's handler does.
func TestLinesWritesEachLineWhole(t *testing.T) {
	rig := newLinesRig(t, false, 16, 1<<20)
	buffer := make([]byte, 0, 64)
	for n := 1; n <= 3; n++ {
		buffer = append(buffer[:0], numbered(n)...)
		if written, err := rig.lines.Write(buffer); written != len(buffer) || err != nil {
			t.Fatalf("Write = %d, %v, want %d, nil", written, err, len(buffer))
		}
		clear(buffer)
	}
	rig.close(t)
	wantLines(t, rig.output.got(), 1, 3)
	rig.want(t, outcomeCounts{written: 3})
}

// A line offered while the output is blocked is taken at once and counts nothing yet: its outcome
// is not known.
func TestLinesNeverBlocksItsCaller(t *testing.T) {
	rig := newLinesRig(t, true, 8, 1<<20)
	testwait.Returns(t, "Write to return with the output blocked", func() { _, _ = rig.lines.Write([]byte(numbered(1))) })
	rig.output.held(t)
	testwait.Returns(t, "Write to return with a line in the blocked output", func() { _, _ = rig.lines.Write([]byte(numbered(2))) })
	rig.want(t, outcomeCounts{})
}

// With the output blocked and the queue full by lines, the next line is dropped, counted at once.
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
	wantWrites(t, rig.output.got(), slices.Insert(numberedLines(1, 4), 1, accessWarn(1))...)
	rig.want(t, outcomeCounts{written: 4, dropped: 1})
}

// The byte bound counts the queued lines' bytes, and a line that fills it exactly is queued; a
// line past it, and a line longer than the whole bound, are dropped.
func TestLinesDropsALinePastItsByteBound(t *testing.T) {
	rig := newLinesRig(t, true, 100, 8)
	for _, queued := range []string{"aaa\n", "bbb\n", "ccc\n"} {
		_, _ = rig.lines.Write([]byte(queued))
		if queued == "aaa\n" {
			rig.output.held(t)
		}
	}
	rig.want(t, outcomeCounts{})
	_, _ = rig.lines.Write([]byte("ddd\n"))
	rig.want(t, outcomeCounts{dropped: 1})
	rig.output.open()
	rig.close(t)
	wantWrites(t, rig.output.got(), "aaa\n", accessWarn(1), "bbb\n", "ccc\n")
	rig.want(t, outcomeCounts{written: 3, dropped: 1})

	whole := newLinesRig(t, false, 100, 8)
	_, _ = whole.lines.Write([]byte("123456789\n"))
	whole.want(t, outcomeCounts{dropped: 1})
	_, _ = whole.lines.Write([]byte("1234567\n"))
	whole.close(t)
	wantWrites(t, whole.output.got(), accessWarn(1), "1234567\n")
}

func TestLinesWithoutRoomDropsEveryLine(t *testing.T) {
	t.Parallel()
	for _, bounds := range []struct{ maxLines, maxBytes int }{{0, 1 << 20}, {-1, 1 << 20}, {8, 0}, {8, -1}} {
		t.Run(fmt.Sprintf("%d lines, %d bytes", bounds.maxLines, bounds.maxBytes), func(t *testing.T) {
			rig := newLinesRig(t, false, bounds.maxLines, bounds.maxBytes)
			rig.offer(1, 1)
			rig.close(t)
			rig.want(t, outcomeCounts{dropped: 1})
		})
	}
}

// Every line offered has one outcome: each of the four is served at 0 before the first line, and
// after drops and a release, written and dropped add up to the lines offered, exactly, and the
// output holds each queued line and one WARN with the number dropped.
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
	wantWrites(t, rig.output.got(), slices.Insert(numberedLines(1, 5), 1, accessWarn(15))...)
}

// A write that fails counts failed, and the next line is still written.
func TestLinesCountsAFailedWrite(t *testing.T) {
	rig := newLinesRig(t, false, 8, 1<<20)
	rig.output.fails = 1
	rig.offer(1, 2)
	rig.close(t)
	wantLines(t, rig.output.got(), 2, 2)
	rig.want(t, outcomeCounts{written: 1, failed: 1})
}

// Close with a healthy output writes every queued line before it returns, and a line offered
// after it is dropped and never written.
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
	rig := newLinesRig(t, true, 8, 1<<20)
	rig.offer(1, 1)
	rig.output.held(t)
	rig.offer(2, 4)
	var abandoned int
	testwait.Returns(t, "Close to return at its bound", func() { abandoned = rig.lines.Close(50 * time.Millisecond) })
	if abandoned != 4 {
		t.Fatalf("Close returned %d abandoned lines, want 4", abandoned)
	}
	rig.want(t, outcomeCounts{abandoned: 4})
	rig.output.open()
	testwait.Receive(t, "the writer to end", rig.lines.stopped)
	rig.want(t, outcomeCounts{abandoned: 4})
	wantLines(t, rig.output.got(), 1, 1)
}

// Close at its bound with one line in a blocked Write and an empty queue abandons that line. The
// Write then returns, and the line it wrote is not counted written: its outcome was set once.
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

// Two goroutines offering lines at once each get their lines to the output whole: every Write the
// output sees is one line some goroutine offered, and every line is seen once.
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
				_, _ = rig.lines.Write([]byte(line))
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
	}), slog.DiscardHandler, nil, 8, 16<<10)
	t.Cleanup(func() { lines.Close(time.Minute) })
	line := []byte(strings.Repeat("x", 512) + "\n")
	allocs := testing.AllocsPerRun(200, func() {
		_, _ = lines.Write(line)
		<-written
	})
	if allocs != 0 {
		t.Fatalf("queueing a line allocated %v times, want 0", allocs)
	}
}

func heldBufferBytes(l *Lines) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	held := 0
	seen := map[*slot]bool{nil: true}
	for _, s := range slices.Concat(l.ring, l.free[:cap(l.free)], []*slot{l.inflight}) {
		if !seen[s] {
			seen[s] = true
			held += cap(s.line)
		}
	}
	return held
}

func TestLinesBoundsTheBuffersItHolds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const maxLines, maxBytes = 16, 64<<10 + 1
		const share, short = 4 << 10, 513
		var gate chan struct{}
		var got []int
		lines := NewLines(writerFunc(func(p []byte) (int, error) {
			<-gate
			got = append(got, len(p))
			return len(p), nil
		}), slog.DiscardHandler, nil, maxLines, maxBytes)
		defer lines.Close(time.Minute)

		full, drained := 0, 0
		burst := func(lengths ...int) {
			t.Helper()
			gate, got = make(chan struct{}), nil
			for _, length := range lengths {
				_, _ = lines.Write(make([]byte, length))
				synctest.Wait()
			}
			full = max(full, heldBufferBytes(lines))
			close(gate)
			synctest.Wait()
			if !slices.Equal(got, lengths) {
				t.Fatalf("the output was given lines of %v bytes, want %v", got, lengths)
			}
			drained = max(drained, heldBufferBytes(lines))
		}
		for _, long := range []int{share + 1, maxBytes - (maxLines-1)*short} {
			for position := range maxLines + 1 {
				lengths := slices.Repeat([]int{short}, maxLines+1)
				lengths[position] = long
				burst(lengths...)
			}
		}
		burst(slices.Repeat([]int{share}, maxLines+1)...)
		burst(append([]int{maxBytes, maxBytes - (maxLines - 1)}, slices.Repeat([]int{1}, maxLines-1)...)...)

		if full > 3*maxBytes {
			t.Errorf("with its queue full, the writer held %d bytes of buffers, want at most %d", full, 3*maxBytes)
		}
		if drained > maxBytes+share {
			t.Errorf("with every line written, the writer held %d bytes of buffers, want at most %d", drained, maxBytes+share)
		}
	})
}

func TestLinesReleasesAbandonedBuffersAfterALateWrite(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const maxLines, maxBytes = 4096, 8 << 20
		gate := make(chan struct{})
		lines := NewLines(writerFunc(func(p []byte) (int, error) {
			<-gate
			return len(p), nil
		}), slog.DiscardHandler, nil, maxLines, maxBytes)
		defer func() {
			if gate != nil {
				close(gate)
			}
			lines.Close(time.Minute)
		}()

		short := make([]byte, 512)
		for range maxLines {
			_, _ = lines.Write(short)
			synctest.Wait()
		}
		close(gate)
		synctest.Wait()

		gate = make(chan struct{})
		_, _ = lines.Write(short)
		synctest.Wait()
		long := make([]byte, 4096)
		for range maxBytes / len(long) {
			_, _ = lines.Write(long)
		}
		if abandoned := lines.Close(0); abandoned != 2049 {
			t.Fatalf("Close abandoned %d lines, want the blocked line and 2048 queued lines", abandoned)
		}
		close(gate)
		gate = nil
		synctest.Wait()
		<-lines.stopped

		if held := heldBufferBytes(lines); held > maxBytes+maxBytes/maxLines {
			t.Fatalf("after abandonment and a late write return, the writer held %d bytes of buffers, want at most %d", held, maxBytes+maxBytes/maxLines)
		}
	})
}

type steppedRig struct {
	linesRig
	entered chan string
	release chan error
}

func newSteppedRig(t *testing.T, warner func(io.Writer) slog.Handler, maxLines int) *steppedRig {
	t.Helper()
	rig := &steppedRig{linesRig: linesRig{registry: metrics.New()}, entered: make(chan string, 16), release: make(chan error, 1)}
	output := writerFunc(func(p []byte) (int, error) {
		rig.entered <- string(p)
		if err := <-rig.release; err != nil {
			return 0, err
		}
		return len(p), nil
	})
	rig.lines = NewLines(output, warner(output), NewLineCounter(rig.registry, LinesMetric, "Access lines"), maxLines, 1<<20)
	t.Cleanup(func() {
		close(rig.release)
		rig.lines.Close(time.Minute)
	})
	return rig
}

func (r *steppedRig) enters(t *testing.T, want string) {
	t.Helper()
	synctest.Wait()
	got := ""
	select {
	case line := <-r.entered:
		got = untimed(line)
	default:
	}
	if got != want {
		t.Fatalf("the output was given %q next, want %q", got, want)
	}
}

func (r *steppedRig) answer(t *testing.T, answer error, next string) {
	t.Helper()
	r.release <- answer
	r.enters(t, next)
}

const noWrite = ""

func TestLinesWarnsOfItsDropsBetweenQueuedLines(t *testing.T) {
	t.Parallel()
	for _, queue := range []struct {
		name   string
		warner func(io.Writer) slog.Handler
		warn   func(dropped int) string
	}{
		{"diagnostic", diagnosticWarner, diagnosticWarn},
		{"access", accessWarner, accessWarn},
	} {
		t.Run(queue.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig := newSteppedRig(t, queue.warner, 2)
				rig.offer(1, 1)
				rig.enters(t, numbered(1))
				rig.offer(2, 6)
				rig.answer(t, nil, queue.warn(3))
				rig.offer(7, 7)
				rig.answer(t, nil, numbered(2))
				rig.offer(8, 9)
				rig.answer(t, nil, queue.warn(2))
				rig.answer(t, nil, numbered(3))
				rig.answer(t, nil, numbered(8))
				rig.answer(t, nil, noWrite)
				rig.want(t, outcomeCounts{written: 4, dropped: 5})
			})
		})
	}
}

func TestLinesAddsTheDropsOfAFailedWarnToTheNext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newSteppedRig(t, diagnosticWarner, 1)
		rig.offer(1, 1)
		rig.enters(t, numbered(1))
		rig.offer(2, 4)
		rig.answer(t, nil, diagnosticWarn(2))
		rig.answer(t, errors.New("the output failed"), numbered(2))
		rig.offer(5, 6)
		rig.answer(t, nil, diagnosticWarn(3))
		rig.answer(t, nil, numbered(5))
		rig.answer(t, nil, noWrite)
		rig.want(t, outcomeCounts{written: 3, dropped: 3})
	})
}

func TestLinesWarnsOfTheDropsBeforeCloseAsItDrains(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newSteppedRig(t, diagnosticWarner, 1)
		rig.offer(1, 1)
		rig.enters(t, numbered(1))
		rig.offer(2, 3)
		rig.answer(t, nil, diagnosticWarn(1))
		rig.offer(4, 4)
		abandoned := make(chan int, 1)
		go func() { abandoned <- rig.lines.Close(time.Minute) }()
		synctest.Wait()
		rig.offer(5, 5)
		rig.answer(t, nil, numbered(2))
		rig.answer(t, nil, diagnosticWarn(1))
		rig.answer(t, nil, noWrite)
		if got := <-abandoned; got != 0 {
			t.Errorf("Close returned %d abandoned lines, want none", got)
		}
		rig.want(t, outcomeCounts{written: 2, dropped: 3})
	})
}

func TestLinesStartsNoWarnAfterCloseReturns(t *testing.T) {
	t.Parallel()
	for _, held := range []struct {
		name string
		warn bool
		want outcomeCounts
	}{
		{"a line held", false, outcomeCounts{dropped: 1, abandoned: 2}},
		{"a WARN held", true, outcomeCounts{written: 1, dropped: 1, abandoned: 1}},
	} {
		t.Run(held.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig := newSteppedRig(t, diagnosticWarner, 1)
				rig.offer(1, 1)
				rig.enters(t, numbered(1))
				rig.offer(2, 3)
				if held.warn {
					rig.answer(t, nil, diagnosticWarn(1))
				}
				if abandoned := rig.lines.Close(time.Second); int64(abandoned) != held.want.abandoned {
					t.Errorf("Close returned %d abandoned lines, want %d", abandoned, held.want.abandoned)
				}
				rig.answer(t, errors.New("the output failed"), noWrite)
				<-rig.lines.stopped
				rig.want(t, held.want)
			})
		})
	}
}

// A request answers while the log pipe is blocked, and no request's answer waits on it: 1,000
// requests through Handler, over a Lines of 64 lines on a writer blocked until the test releases
// it, each answer within a second (a request that waited on the writer would wait until the
// release, which comes after the last answer, so the span only bounds a loaded machine's answer
// from above, as the base's control bounds its first answer).
// The release then writes the line the writer held, the WARN of the drops and the 64 queued: 65
// written and 935 dropped of the 1,000. The base's access logger fails the same requests
// (testdata/base_blocked_pipe_test.go).
func TestABlockedLogPipeDelaysNoRequest(t *testing.T) {
	const requests, queue = 1000, 64
	rig := newLinesRig(t, true, queue, 8<<20)
	t.Cleanup(SetOutput(rig.lines))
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
	got := rig.output.got()
	if len(got) != queue+2 || len(accesslogtest.Lines(strings.Join(got, ""))) != queue+1 {
		t.Fatalf("the output was given %d writes, want the held line, the WARN and the %d queued request lines", len(got), queue)
	}
	wantWrites(t, got[1:2], accessWarn(requests-queue-1))
}

// The line of a member of a read of several (Member) is written as the request's own line is:
// one JSON object of the Cloud Logging handler, through the writer SetOutput installed, which
// counts it. The default logger is the server's text handler and shares the writer's output, as
// stderr is both, and that output is blocked while the request runs: the request still ends, and
// once the output takes lines, each write it was given is one JSON object, the member's line with
// the members it names in their order.
func TestAMemberLineIsOneJSONObjectThroughTheWriter(t *testing.T) {
	rig := newLinesRig(t, true, 8, 1<<20)
	logtest.SetDefault(t, slog.NewTextHandler(rig.output, nil))
	t.Cleanup(SetOutput(rig.lines))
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

// The line's time and elapsed_ms are the request's own, read when it ended: the writer writes the
// line 200 ms later, and the line still names the moment the request ended and the 30 ms it took.
func TestTheLineKeepsItsCompletionTime(t *testing.T) {
	rig := newLinesRig(t, true, 8, 1<<20)
	t.Cleanup(SetOutput(rig.lines))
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
