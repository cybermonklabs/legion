package accesslog

import (
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

// LinesMetric counts every access line the server's writer (Lines) was offered, once, by its
// outcome: LineWritten, LineDropped, LineFailed or LineAbandoned.
const LinesMetric = "envoy_dispatch_access_lines_total"

// The outcomes of LinesMetric: the label values of its `outcome`.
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

// outcomeLabels are the four outcome labels, made once so the count of a line builds none.
var outcomeLabels = map[string][][2]string{
	LineWritten:   {{"outcome", LineWritten}},
	LineDropped:   {{"outcome", LineDropped}},
	LineFailed:    {{"outcome", LineFailed}},
	LineAbandoned: {{"outcome", LineAbandoned}},
}

// abandonedMessage is the WARN line Close writes, on the default logger, for the lines it gave up
// on.
const abandonedMessage = "dispatch: access lines abandoned at shutdown"

// Slot states: a slot's outcome is set once, by a compare-and-swap from slotQueued.
const (
	slotQueued int32 = iota
	slotWritten
	slotFailed
	slotAbandoned
)

// slot is one queued line and the one outcome it will count.
type slot struct {
	line  []byte
	state atomic.Int32
}

// Lines is the io.Writer the request line is encoded into (SetOutput), which moves the write of
// each line off the request's goroutine: Write copies the line into a queue bounded in lines and
// in bytes and returns at once, whatever its output does, and one goroutine writes each queued
// line to the output with one Write, so a line never interleaves with another writer's line on a
// file. A line that would pass either bound is dropped. Each line gets exactly one outcome in
// LinesMetric: the line in the output's Write is in a slot whose outcome is set once, by a
// compare-and-swap, either by that Write's return (written or failed) or by Close at its bound
// (abandoned), so a Write that returns after the bound counts nothing.
type Lines struct {
	out      io.Writer
	outcomes *metrics.Counter
	maxLines int
	maxBytes int

	mu sync.Mutex
	// ring holds the queued slots, count of them from head, in order. It grows by doubling up to
	// maxLines, so a queue that stays short allocates once.
	ring  []*slot
	head  int
	count int
	// bytes is the length of the queued lines (not the one the writer holds).
	bytes int
	// free are the slots whose lines were written, with their buffers, for the next line.
	free []*slot
	// inflight is the slot the writer goroutine holds in the output's Write.
	inflight *slot
	closed   bool

	wake      chan struct{}
	stopped   chan struct{}
	closeOnce sync.Once
}

// NewLines is a writer to out that queues at most maxLines lines and maxBytes bytes of them,
// counting each line's outcome in registry's LinesMetric, and starts the goroutine that writes
// them. Every outcome is served from the start, at 0 until its first line, so a reader of a rise
// between two scrapes counts the first line dropped, failed or abandoned. A nil registry counts
// nothing. The caller closes it (Close).
func NewLines(out io.Writer, registry *metrics.Registry, maxLines, maxBytes int) *Lines {
	l := &Lines{
		out:      out,
		maxLines: maxLines,
		maxBytes: maxBytes,
		wake:     make(chan struct{}, 1),
		stopped:  make(chan struct{}),
	}
	if registry != nil {
		l.outcomes = registry.NewCounter(LinesMetric, "Access lines offered to the writer, by outcome: written, dropped (the queue was full or closed), failed (the output's write failed) and abandoned (still queued, or in a write that had not returned, when the shutdown's bound ran out)")
		for _, labels := range outcomeLabels {
			l.outcomes.Declare(labels...)
		}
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
		l.mu.Unlock()
		l.add(LineDropped, 1)
		return len(line), nil
	}
	var queued *slot
	if n := len(l.free); n > 0 {
		queued, l.free = l.free[n-1], l.free[:n-1]
	} else {
		queued = new(slot)
	}
	queued.line = append(queued.line[:0], line...)
	queued.state.Store(slotQueued)
	l.push(queued)
	l.bytes += len(queued.line)
	l.mu.Unlock()
	select {
	case l.wake <- struct{}{}:
	default:
	}
	return len(line), nil
}

// push appends s to the ring. The caller holds mu and has checked count against maxLines.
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

// pop takes the oldest queued slot, or nil when none is queued, and marks it the one in flight.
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

// run writes the queued lines, one Write each, until Close has been called and none is left.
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
		// A line Close gave up between its pop and this point is no longer ours to write.
		if s.state.Load() == slotQueued {
			outcome := slotWritten
			if _, err := l.out.Write(s.line); err != nil {
				outcome = slotFailed
			}
			if s.state.CompareAndSwap(slotQueued, outcome) {
				if outcome == slotWritten {
					l.add(LineWritten, 1)
				} else {
					l.add(LineFailed, 1)
				}
			}
		}
		l.mu.Lock()
		l.inflight = nil
		l.free = append(l.free, s)
		l.mu.Unlock()
	}
}

// Close stops taking lines (a line offered after it is dropped), waits for the writer to write
// the queued ones for at most bound, then counts each line still queued or held in a Write
// abandoned and returns, whatever the output is doing: a blocked output is left blocked, in a
// goroutine nothing waits for, and a Write that returns after the bound counts nothing. When it
// abandoned any line it hands one WARN line, naming the count, to a goroutine of its own, which
// writes it on the default logger whenever that logger's output takes it; Close does not wait for
// that write. A second Close waits for the first and does nothing more. Close of a nil *Lines
// does nothing.
func (l *Lines) Close(bound time.Duration) {
	if l == nil {
		return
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
			return
		case <-timer.C:
		}
		abandoned := l.abandon()
		if abandoned == 0 {
			return
		}
		logger := slog.Default()
		go logger.Warn(abandonedMessage, "lines", abandoned, "bound", bound.String())
	})
}

// abandon counts each slot still queued, and the one in flight, abandoned where its outcome is
// still unset, empties the queue and returns how many lines it counted.
func (l *Lines) abandon() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	abandoned := 0
	take := func(s *slot) {
		if s != nil && s.state.CompareAndSwap(slotQueued, slotAbandoned) {
			abandoned++
		}
	}
	for i := range l.count {
		index := (l.head + i) % len(l.ring)
		take(l.ring[index])
		l.ring[index] = nil
	}
	l.count, l.bytes = 0, 0
	take(l.inflight)
	l.add(LineAbandoned, int64(abandoned))
	return abandoned
}

// add counts n lines of outcome.
func (l *Lines) add(outcome string, n int64) {
	l.outcomes.Add(n, outcomeLabels[outcome]...)
}
