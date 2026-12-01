// The lines a connection's callbacks write, written off nats.go's callback goroutine.

package bus

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

// callbackLineBound is how many lines one connection's writer (callbackLines) holds at once, the
// line it is writing among them. Each event of a connection hands over only a few lines: a
// disconnect, a reconnect, at most one failed reconnect attempt a minute (reconnectErrEvery), and an
// async error for each KV watcher whose consumer misses its heartbeats while the connection is
// down. So a sink that waits seconds on one write (up to 2.8 s measured on a loaded builds node)
// leaves the writer holding far fewer lines than the bound. The bound caps what a sink that never
// returns can pin: 1024 lines of a few attributes each, under a megabyte for one connection.
const callbackLineBound = 1024

// callbackLinesDropped is the WARN a writer writes once it has written the lines it held, when it
// dropped lines at its bound.
const callbackLinesDropped = "envoy nats connection lines dropped at the writer's bound"

// callbackLine is one line a callback hands over: the moment it was handed over, which its record
// keeps as its time, its level, and its message and attributes, each read on the callback
// goroutine.
type callbackLine struct {
	at      time.Time
	level   slog.Level
	message string
	attrs   []slog.Attr
}

// callbackLines writes the lines of one connection's callbacks to logger. nats.go runs every
// callback of a connection on one goroutine, one after another. A callback that wrote its line
// there would hold every later event of the connection for as long as the write waited on its sink
// (a file under write-back, a full pipe). So a callback hands its line over (hand) and returns at
// once. A goroutine of the writer's own writes the lines one at a time, in the order they were
// handed over, and ends once it has written every line it holds, as Client.workThroughReconnects
// does, so an idle connection holds no goroutine. The writer holds at most callbackLineBound lines.
// A line handed over at the bound is dropped and counted. Once the writer has written what it held,
// it writes one WARN that names the connection and how many lines it dropped.
type callbackLines struct {
	logger *slog.Logger
	// name is the connection's, which the WARN of dropped lines names.
	name string

	mu sync.Mutex
	// held are the lines handed over and not yet written, oldest first. While the goroutine
	// runs, the first is the one it is writing.
	held []callbackLine
	// writing says whether the goroutine runs.
	writing bool
	// dropped counts the lines dropped at the bound since the last WARN of them.
	dropped int
	// closed, when not nil, is the close whose line was handed over (handClose). The goroutine
	// releases it once it has written every line it holds.
	closed *closeLines
}

// newCallbackLines is the writer of one connection's callback lines, writing to logger. name is
// the connection's.
func newCallbackLines(logger *slog.Logger, name string) *callbackLines {
	return &callbackLines{logger: logger, name: name}
}

// hand takes a line from a callback and returns at once. The writer's goroutine writes it once it
// has written the lines handed over before it.
func (w *callbackLines) hand(level slog.Level, message string, attrs ...slog.Attr) {
	w.handOver(callbackLine{at: time.Now(), level: level, message: message, attrs: attrs}, nil)
}

// handClose is hand for the line of the close that registerClose registered, the last line of its
// connection. The writer releases the close once it has written that line and every line before it
// (awaitCloseLines).
func (w *callbackLines) handClose(closed *closeLines, level slog.Level, message string, attrs ...slog.Attr) {
	w.handOver(callbackLine{at: time.Now(), level: level, message: message, attrs: attrs}, closed)
}

// handOver holds line, or counts it as dropped at the bound, and starts the writer's goroutine when
// it does not run. closed, when not nil, is released once the goroutine has written every line it
// holds.
func (w *callbackLines) handOver(line callbackLine, closed *closeLines) {
	w.mu.Lock()
	if len(w.held) < callbackLineBound {
		w.held = append(w.held, line)
	} else {
		w.dropped++
	}
	if closed != nil {
		w.closed = closed
	}
	start := !w.writing
	w.writing = true
	w.mu.Unlock()
	if start {
		go w.writeHeld()
	}
}

// writeHeld writes the held lines, oldest first, then the WARN of the lines it dropped, if any.
// It returns once it holds no line, and then releases a close whose line was handed over.
func (w *callbackLines) writeHeld() {
	w.mu.Lock()
	for {
		if len(w.held) > 0 {
			line := w.held[0]
			w.mu.Unlock()
			w.write(line)
			w.mu.Lock()
			w.held[0] = callbackLine{}
			w.held = w.held[1:]
			continue
		}
		if w.dropped > 0 {
			dropped := w.dropped
			w.dropped = 0
			w.mu.Unlock()
			w.write(callbackLine{at: time.Now(), level: slog.LevelWarn, message: callbackLinesDropped, attrs: []slog.Attr{
				slog.String("name", w.name), slog.Int("dropped", dropped), slog.Int("bound", callbackLineBound),
			}})
			w.mu.Lock()
			continue
		}
		closed := w.closed
		w.held, w.closed, w.writing = nil, nil, false
		w.mu.Unlock()
		closed.release()
		return
	}
}

// write writes line to the writer's logger as slog.Logger.LogAttrs writes a record, but with the
// moment the line was handed over as the record's time, not the moment of the write.
func (w *callbackLines) write(line callbackLine) {
	ctx := context.Background()
	handler := w.logger.Handler()
	if !handler.Enabled(ctx, line.level) {
		return
	}
	record := slog.NewRecord(line.at, line.level, line.message, 0)
	record.AddAttrs(line.attrs...)
	_ = handler.Handle(ctx, record)
}

// closingConnections holds the close of each connection whose close callback has begun and whose
// writer has not yet written every line of it, by the connection (*nats.Conn to *closeLines). A
// failed start waits on it, so its close's lines are written before its constructor returns
// (awaitCloseLines, closeSettled).
var closingConnections sync.Map

// closeLines is the close of one connection: written is closed once the connection's writer has
// written the close's line and every line handed over before it.
type closeLines struct {
	conn    *nats.Conn
	written chan struct{}
}

// registerClose registers the close of nc. The close callback calls it before it reports the
// close, so from then on awaitCloseLines waits for the close's lines, and it hands the close's line
// over with handClose.
func registerClose(nc *nats.Conn) *closeLines {
	closed := &closeLines{conn: nc, written: make(chan struct{})}
	closingConnections.Store(nc, closed)
	return closed
}

// release records that the close's lines are written. A nil close has nothing to release.
func (c *closeLines) release() {
	if c == nil {
		return
	}
	closingConnections.CompareAndDelete(c.conn, c)
	close(c.written)
}

// awaitCloseLines waits until the writer of nc's callback lines has written the line of nc's close
// and every line handed over before it, or until bound fires. It reports whether the lines were
// written first. It waits for nothing when no close of nc is registered (registerClose): its close
// callback has not begun, or its lines are all written.
func awaitCloseLines(nc *nats.Conn, bound <-chan time.Time) bool {
	registered, ok := closingConnections.Load(nc)
	if !ok {
		return true
	}
	select {
	case <-registered.(*closeLines).written:
		return true
	case <-bound:
		return false
	}
}
