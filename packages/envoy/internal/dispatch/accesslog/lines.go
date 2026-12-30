package accesslog

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

// LinesMetric counts each line offered to Lines by kind and outcome.
const LinesMetric = "envoy_dispatch_access_lines_total"

// LineKind is what a line offered to Lines reports.
type LineKind uint8

const (
	// RequestLine is a request's access-log line.
	RequestLine LineKind = iota
	// ErrorLine is an ERROR line on a request's 500 path.
	ErrorLine
	// SearchWriteLine is the line of one item of a committed searchable write.
	SearchWriteLine
)

var lineKinds = [...]string{RequestLine: "request", ErrorLine: "error", SearchWriteLine: "search_write"}

const (
	// LineWritten is a line the output took whole.
	LineWritten = "written"
	// LineDropped is a line offered while the queue was full or closed.
	LineDropped = "dropped"
	// LineFailed is a line whose output write failed.
	LineFailed = "failed"
	// LineAbandoned is a queued or in-flight line left at the shutdown bound.
	LineAbandoned = "abandoned"
)

var lineLabels = func() [len(lineKinds)]map[string][][2]string {
	var labels [len(lineKinds)]map[string][][2]string
	for index, kind := range lineKinds {
		labels[index] = make(map[string][][2]string, 4)
		for _, outcome := range []string{LineWritten, LineDropped, LineFailed, LineAbandoned} {
			labels[index][outcome] = [][2]string{{"kind", kind}, {"outcome", outcome}}
		}
	}
	return labels
}()

const abandonedMessage = "dispatch: access lines abandoned at shutdown"

const droppedMessage = "dispatch: access lines dropped"

type slot struct {
	line []byte
	kind LineKind
}

type lineCounts [len(lineKinds)]int64

// Lines moves the lines of every kind through one FIFO bounded in lines and bytes.
// Offering a line never waits for the output, and each offered line has exactly one outcome.
// Close bounds the drain without waiting for a blocked output.
type Lines struct {
	out      io.Writer
	outcomes *metrics.Counter
	maxLines int
	maxBytes int

	mu       sync.Mutex
	ring     []*slot
	head     int
	count    int
	bytes    int
	free     []*slot
	inflight *slot
	closed   bool
	dropped  lineCounts

	wake      chan struct{}
	stopped   chan struct{}
	closeOnce sync.Once
}

// NewLines starts a writer to out with a queue bounded by maxLines and maxBytes.
// Every kind/outcome pair is declared at zero before it starts. A nil registry counts nothing.
// The caller closes it with Close.
func NewLines(out io.Writer, registry *metrics.Registry, maxLines, maxBytes int) *Lines {
	l := &Lines{
		out: out, maxLines: maxLines, maxBytes: maxBytes,
		wake: make(chan struct{}, 1), stopped: make(chan struct{}),
	}
	if registry != nil {
		l.outcomes = registry.NewCounter(LinesMetric, "Request, ERROR and searchable write lines offered to the writer, by kind and outcome: written, dropped, failed or abandoned")
		for _, outcomes := range lineLabels {
			for _, labels := range outcomes {
				l.outcomes.Declare(labels...)
			}
		}
	}
	go l.run()
	return l
}

// Writer queues lines of kind on the shared FIFO.
func (l *Lines) Writer(kind LineKind) io.Writer { return lineWriter{lines: l, kind: kind} }

type lineWriter struct {
	lines *Lines
	kind  LineKind
}

func (w lineWriter) Write(line []byte) (int, error) {
	l := w.lines
	l.mu.Lock()
	if l.closed || l.count >= l.maxLines || l.bytes+len(line) > l.maxBytes {
		l.add(w.kind, LineDropped, 1)
		if !l.closed {
			l.dropped[w.kind]++
		}
		l.mu.Unlock()
		l.signal()
		return len(line), nil
	}
	var queued *slot
	if n := len(l.free); n > 0 {
		queued, l.free = l.free[n-1], l.free[:n-1]
	} else {
		queued = new(slot)
	}
	queued.line, queued.kind = append(queued.line[:0], line...), w.kind
	l.push(queued)
	l.bytes += len(queued.line)
	l.mu.Unlock()
	l.signal()
	return len(line), nil
}

func (l *Lines) signal() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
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

func (l *Lines) run() {
	defer close(l.stopped)
	warnings := slog.NewTextHandler(l.out, nil)
	warned := false
	for {
		l.mu.Lock()
		if l.dropped != (lineCounts{}) && !warned {
			dropped := l.dropped
			l.dropped = lineCounts{}
			l.mu.Unlock()
			if warnings.Handle(context.Background(), droppedWarning(dropped)) != nil {
				l.keepDropped(dropped)
			}
			warned = true
			continue
		}
		if l.count == 0 {
			done, owed := l.closed, l.dropped != (lineCounts{})
			l.mu.Unlock()
			if done && !owed {
				return
			}
			if !done {
				<-l.wake
			}
			warned = false
			continue
		}
		warned = false
		s := l.ring[l.head]
		l.ring[l.head] = nil
		l.head = (l.head + 1) % len(l.ring)
		l.count--
		l.bytes -= len(s.line)
		l.inflight = s
		l.mu.Unlock()
		outcome := LineWritten
		if _, err := l.out.Write(s.line); err != nil {
			outcome = LineFailed
		}
		l.mu.Lock()
		if l.inflight == s {
			l.add(s.kind, outcome, 1)
			l.inflight = nil
		}
		l.free = append(l.free, s)
		l.mu.Unlock()
	}
}

func droppedWarning(dropped lineCounts) slog.Record {
	record := slog.NewRecord(time.Now(), slog.LevelWarn, droppedMessage, 0)
	for index, kind := range lineKinds {
		record.AddAttrs(slog.Int64(kind, dropped[index]))
	}
	return record
}

func (l *Lines) keepDropped(dropped lineCounts) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	for index, count := range dropped {
		l.dropped[index] += count
	}
}

// Close stops taking lines, drains for at most bound, then counts queued and in-flight lines
// abandoned. A shutdown WARN is written directly by a separate goroutine, so Close does not
// wait for it. Lines offered after Close count dropped. A nil receiver does nothing.
func (l *Lines) Close(bound time.Duration) {
	if l == nil {
		return
	}
	l.closeOnce.Do(func() {
		l.mu.Lock()
		l.closed = true
		l.mu.Unlock()
		l.signal()
		timer := time.NewTimer(bound)
		defer timer.Stop()
		select {
		case <-l.stopped:
			return
		case <-timer.C:
		}
		if abandoned := l.abandon(); abandoned > 0 {
			logger := slog.Default()
			go logger.Warn(abandonedMessage, "lines", abandoned, "bound", bound.String())
		}
	})
}

func (l *Lines) abandon() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	abandoned := l.count
	for i := range l.count {
		index := (l.head + i) % len(l.ring)
		l.add(l.ring[index].kind, LineAbandoned, 1)
		l.ring[index] = nil
	}
	l.count, l.bytes = 0, 0
	if l.inflight != nil {
		abandoned++
		l.add(l.inflight.kind, LineAbandoned, 1)
		l.inflight = nil
	}
	return abandoned
}

func (l *Lines) add(kind LineKind, outcome string, n int64) {
	l.outcomes.Add(n, lineLabels[kind][outcome]...)
}
