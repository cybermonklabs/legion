package accesslog

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

// LinesMetric counts every access line the server's writer (Lines) was offered, once, by its
// outcome: LineWritten, LineDropped, LineFailed or LineAbandoned.
const LinesMetric = "envoy_dispatch_access_lines_total"

// The outcomes of a counter of lines (NewLineCounter): the label values of its `outcome`.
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

// Outcomes returns the outcomes a counter of lines (NewLineCounter) serves, each at 0 until its
// first line, in sorted order.
func Outcomes() []string {
	return slices.Sorted(maps.Keys(outcomeLabels))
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
//
// After a full queue dropped a line, the next write that goroutine starts is a WARN with the number
// of Writes the full queue dropped since the last WARN. A queued line is written between two WARNs.
// A WARN takes no place in the queue and has no outcome, and the number of one whose write failed
// is added to the next.
type Lines struct {
	out      io.Writer
	warn     slog.Handler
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
	dropped  int64
	warned   bool

	wake      chan struct{}
	stopped   chan struct{}
	closeOnce sync.Once
}

// NewLineCounter registers the counter name of the outcomes of lines, which its help names. Every
// outcome is served from the start, at 0 until its first line, so a reader of a rise between two
// scrapes counts the first line dropped, failed or abandoned.
func NewLineCounter(registry *metrics.Registry, name, lines string) *metrics.Counter {
	outcomes := registry.NewCounter(name, lines+" offered to the writer, by outcome: written, dropped (the queue was full or closed), failed (the output's write failed) and abandoned (still queued, or in a write that had not returned, when the shutdown's bound ran out)")
	for _, outcome := range Outcomes() {
		outcomes.Declare(outcomeLabels[outcome]...)
	}
	return outcomes
}

// NewLines is a writer to out that queues at most maxLines lines and maxBytes bytes of them,
// counting each line's outcome in outcomes (NewLineCounter), which more than one Lines may share,
// and starts the goroutine that writes them. A nil outcomes counts nothing. warn writes to out too,
// one Write for each record, in the form of the queue's own lines, and carries what names the
// queue: the goroutine gives it the WARN after a drop. For positive bounds, the capacities of all
// buffers it holds, including queued, in-flight and recycled buffers, add up to at most 3*maxBytes,
// and to at most maxBytes+maxBytes/maxLines while no line is queued or in a Write: it keeps no
// buffer larger than maxBytes/maxLines. The caller closes it (Close).
func NewLines(out io.Writer, warn slog.Handler, outcomes *metrics.Counter, maxLines, maxBytes int) *Lines {
	l := &Lines{
		out:      out,
		warn:     warn,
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
// has no room for, or one offered after Close, is counted dropped. One Write may hold several
// lines, which are queued, written or dropped together, and take one place and count as one.
func (l *Lines) Write(line []byte) (int, error) {
	l.mu.Lock()
	if l.closed || l.count >= l.maxLines || l.bytes+len(line) > l.maxBytes {
		if !l.closed {
			l.dropped++
		}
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

func (l *Lines) next() (queued *slot, dropped int64, done bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.dropped > 0 && !l.warned:
		dropped, l.dropped, l.warned = l.dropped, 0, true
		return nil, dropped, false
	case l.count > 0:
		l.warned = false
		return l.pop(), 0, false
	default:
		return nil, 0, l.closed
	}
}

func (l *Lines) pop() *slot {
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
		queued, dropped, done := l.next()
		switch {
		case queued != nil:
			l.writeLine(queued)
		case dropped > 0:
			l.writeWarn(dropped)
		case done:
			return
		default:
			<-l.wake
		}
	}
}

func (l *Lines) writeLine(s *slot) {
	outcome := LineWritten
	if _, err := l.out.Write(s.line); err != nil {
		outcome = LineFailed
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inflight == s {
		l.add(outcome, 1)
		l.inflight = nil
	}
	if cap(s.line) > l.maxKept {
		s.line = nil
	}
	l.free = append(l.free, s)
}

func (l *Lines) writeWarn(dropped int64) {
	record := slog.NewRecord(time.Now(), slog.LevelWarn, "dispatch: a full queue dropped log writes", 0)
	record.AddAttrs(slog.Int64("dropped", dropped))
	if err := l.warn.Handle(context.Background(), record); err != nil {
		l.mu.Lock()
		l.dropped += dropped
		l.mu.Unlock()
	}
}

// Close stops taking lines (a line offered after it is dropped), waits for the writer to write
// the queued ones, and the WARN of the drops before it, for at most bound, then counts each line
// still queued or held in a Write abandoned and returns their number, whatever the output is doing:
// a blocked output is left blocked, in a goroutine nothing waits for, and a Write that returns after
// the bound counts nothing. A second Close waits for the first and returns 0. Close of a nil *Lines
// does nothing.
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
	l.count, l.bytes, l.dropped = 0, 0, 0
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
