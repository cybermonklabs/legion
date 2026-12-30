package accesslog

import (
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

// LinesMetric counts each line offered to Lines by kind and outcome.
const LinesMetric = "envoy_dispatch_access_lines_total"

const (
	// RequestLine is a request's access-log line.
	RequestLine = "request"
	// ErrorLine is an ERROR line on a request's 500 path.
	ErrorLine = "error"
	// SearchWriteLine is the line of one item of a committed searchable write.
	SearchWriteLine = "search_write"
	// LineWritten is a line the output took whole.
	LineWritten = "written"
	// LineDropped is a line offered while the queue was full or closed.
	LineDropped = "dropped"
	// LineFailed is a line whose output write failed.
	LineFailed = "failed"
	// LineAbandoned is a queued or in-flight line left at the shutdown bound.
	LineAbandoned = "abandoned"
)

var lineKinds = [...]string{RequestLine, ErrorLine, SearchWriteLine}

var lineLabels = func() map[string]map[string][][2]string {
	labels := make(map[string]map[string][][2]string, len(lineKinds))
	for _, kind := range lineKinds {
		labels[kind] = make(map[string][][2]string, 4)
		for _, outcome := range []string{LineWritten, LineDropped, LineFailed, LineAbandoned} {
			labels[kind][outcome] = [][2]string{{"kind", kind}, {"outcome", outcome}}
		}
	}
	return labels
}()

const abandonedMessage = "dispatch: access lines abandoned at shutdown"

const droppedMessage = "dispatch: access lines dropped"

type slot struct {
	line []byte
	kind string
}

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
	dropped  [len(lineKinds)]int64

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

// Writer queues lines of kind, which is RequestLine, ErrorLine or SearchWriteLine, on the shared FIFO.
func (l *Lines) Writer(kind string) io.Writer { return lineWriter{lines: l, kind: kind} }

type lineWriter struct {
	lines *Lines
	kind  string
}

func (w lineWriter) Write(line []byte) (int, error) {
	l := w.lines
	l.mu.Lock()
	if l.closed || l.count >= l.maxLines || l.bytes+len(line) > l.maxBytes {
		l.add(w.kind, LineDropped, 1)
		if !l.closed {
			l.dropped[slices.Index(lineKinds[:], w.kind)]++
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
	warnings := slog.New(slog.NewTextHandler(l.out, nil))
	for {
		l.mu.Lock()
		if dropped := l.dropped; dropped != [len(lineKinds)]int64{} {
			l.dropped = [len(lineKinds)]int64{}
			l.mu.Unlock()
			counts := make([]any, 0, 2*len(lineKinds))
			for index, kind := range lineKinds {
				counts = append(counts, kind, dropped[index])
			}
			warnings.Warn(droppedMessage, counts...)
			continue
		}
		if l.count == 0 {
			done := l.closed
			l.mu.Unlock()
			if done {
				return
			}
			<-l.wake
			continue
		}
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

func (l *Lines) add(kind, outcome string, n int64) {
	l.outcomes.Add(n, lineLabels[kind][outcome]...)
}
