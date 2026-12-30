package accesslog

import (
	"io"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

// LinesMetric counts every access line the server's writer (Lines) was offered, once, by its
// outcome: LineWritten, LineDropped, LineFailed or LineAbandoned.
const LinesMetric = "envoy_dispatch_access_lines_total"

// DiagnosticLinesMetric counts, by the same outcomes, the log lines that go through cmd/dispatch's
// diagnostic queue and its stop-report queue, each a Lines of its own. Lines offered in one Write
// count once.
const DiagnosticLinesMetric = "envoy_dispatch_diagnostic_lines_total"

// The outcomes of LinesMetric and DiagnosticLinesMetric: the label values of their `outcome`.
const (
	// LineWritten is a line the writer's output took whole.
	LineWritten = "written"
	// LineDropped is a line offered while the queue held its most lines or bytes, or after Close.
	LineDropped = "dropped"
	// LineFailed is a line whose output's Write returned an error.
	LineFailed = "failed"
	// LineAbandoned is a line still queued, or held in a Write that had not returned, when
	// Close's bound ran out.
	LineAbandoned = "abandoned"
)

var outcomeLabels = map[string][][2]string{
	LineWritten:   {{"outcome", LineWritten}},
	LineDropped:   {{"outcome", LineDropped}},
	LineFailed:    {{"outcome", LineFailed}},
	LineAbandoned: {{"outcome", LineAbandoned}},
}

type slot struct {
	line []byte
}

// Lines is an io.Writer that moves the write of each line off its writer's goroutine, as the
// request line's (SetOutput) off the request's: Write copies the line into a queue bounded in
// lines and in bytes and returns at once, whatever its output does, and one goroutine writes each
// queued line to the output with one Write, so a line never interleaves with another writer's line
// on a file. A line that would pass either bound is dropped. Each line gets exactly one outcome in
// the counter: counting a completed Write and retiring its in-flight slot hold the same lock as
// Close's abandonment, so Close cannot return before that outcome is counted. A Write that
// returns after its slot was abandoned counts nothing.
type Lines struct {
	out      io.Writer
	outcomes *metrics.Counter
	maxLines int
	maxBytes int
	maxKept  int

	mu       sync.Mutex
	ring     []*slot
	head     int
	count    int
	bytes    int
	free     []*slot
	inflight *slot
	closed   bool

	wake      chan struct{}
	stopped   chan struct{}
	closeOnce sync.Once
}

// NewLineCounter registers the counter name of the outcomes of lines, which its help names. Every
// outcome is served from the start, at 0 until its first line, so a reader of a rise between two
// scrapes counts the first line dropped, failed or abandoned.
func NewLineCounter(registry *metrics.Registry, name, lines string) *metrics.Counter {
	outcomes := registry.NewCounter(name, lines+" offered to the writer, by outcome: written, dropped (the queue was full or closed), failed (the output's write failed) and abandoned (still queued, or in a write that had not returned, when the shutdown's bound ran out)")
	for _, labels := range outcomeLabels {
		outcomes.Declare(labels...)
	}
	return outcomes
}

// NewLines is a writer to out that queues at most maxLines lines and maxBytes bytes of them,
// counting each line's outcome in outcomes (NewLineCounter), which more than one Lines may share,
// and starts the goroutine that writes them. A nil outcomes counts nothing. For positive bounds,
// the capacities of all buffers it holds, including queued, in-flight and recycled buffers, add
// up to at most 3*maxBytes, and to at most maxBytes+maxBytes/maxLines while no line is queued or
// in a Write: it keeps no buffer larger than maxBytes/maxLines. The caller closes it (Close).
func NewLines(out io.Writer, outcomes *metrics.Counter, maxLines, maxBytes int) *Lines {
	l := &Lines{
		out:      out,
		outcomes: outcomes,
		maxLines: maxLines,
		maxBytes: maxBytes,
		maxKept:  maxBytes / max(maxLines, 1),
		wake:     make(chan struct{}, 1),
		stopped:  make(chan struct{}),
	}
	go l.run()
	return l
}

// Write queues a copy of line and returns len(line) and nil, whatever the output is doing: it
// waits on nothing but the queue's own lock, which no write to the output holds. A line the queue
// has no room for, or one offered after Close, is counted dropped.
func (l *Lines) Write(line []byte) (int, error) {
	l.mu.Lock()
	if l.closed || l.count >= l.maxLines || l.bytes+len(line) > l.maxBytes {
		l.add(LineDropped, 1)
		l.mu.Unlock()
		return len(line), nil
	}
	var queued *slot
	if n := len(l.free); n > 0 {
		queued = l.free[n-1]
		l.free[n-1] = nil
		l.free = l.free[:n-1]
	} else {
		queued = new(slot)
	}
	if cap(queued.line) < len(line) {
		queued.line = make([]byte, 0, len(line))
	}
	queued.line = append(queued.line[:0], line...)
	l.push(queued)
	l.bytes += len(queued.line)
	l.mu.Unlock()
	select {
	case l.wake <- struct{}{}:
	default:
	}
	return len(line), nil
}

func (l *Lines) push(s *slot) {
	if l.count == len(l.ring) {
		grown := make([]*slot, min(max(2*len(l.ring), 8), l.maxLines))
		for i := range l.count {
			grown[i] = l.ring[(l.head+i)%len(l.ring)]
		}
		l.ring, l.head = grown, 0
	}
	l.ring[(l.head+l.count)%len(l.ring)] = s
	l.count++
}

func (l *Lines) pop() *slot {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.count == 0 {
		return nil
	}
	s := l.ring[l.head]
	l.ring[l.head] = nil
	l.head = (l.head + 1) % len(l.ring)
	l.count--
	l.bytes -= len(s.line)
	l.inflight = s
	return s
}

func (l *Lines) run() {
	defer close(l.stopped)
	for {
		s := l.pop()
		if s == nil {
			l.mu.Lock()
			done := l.closed && l.count == 0
			l.mu.Unlock()
			if done {
				return
			}
			<-l.wake
			continue
		}
		outcome := LineWritten
		if _, err := l.out.Write(s.line); err != nil {
			outcome = LineFailed
		}
		l.mu.Lock()
		if l.inflight == s {
			l.add(outcome, 1)
			l.inflight = nil
		}
		if cap(s.line) > l.maxKept {
			s.line = nil
		}
		l.free = append(l.free, s)
		l.mu.Unlock()
	}
}

// Close stops taking lines (a line offered after it is dropped), waits for the writer to write
// the queued ones for at most bound, then counts each line still queued or held in a Write
// abandoned and returns their number, whatever the output is doing: a blocked output is left
// blocked, in a goroutine nothing waits for, and a Write that returns after the bound counts
// nothing. A second Close waits for the first and returns 0. Close of a nil *Lines does nothing.
func (l *Lines) Close(bound time.Duration) (abandoned int) {
	if l == nil {
		return 0
	}
	l.closeOnce.Do(func() {
		l.mu.Lock()
		l.closed = true
		l.mu.Unlock()
		select {
		case l.wake <- struct{}{}:
		default:
		}
		timer := time.NewTimer(bound)
		defer timer.Stop()
		select {
		case <-l.stopped:
		case <-timer.C:
			abandoned = l.abandon()
		}
	})
	return abandoned
}

func (l *Lines) abandon() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	abandoned := l.count
	for i := range l.count {
		index := (l.head + i) % len(l.ring)
		l.ring[index] = nil
	}
	l.count, l.bytes = 0, 0
	if l.inflight != nil {
		abandoned++
		l.inflight = nil
	}
	l.add(LineAbandoned, int64(abandoned))
	return abandoned
}

func (l *Lines) add(outcome string, n int64) {
	l.outcomes.Add(n, outcomeLabels[outcome]...)
}
