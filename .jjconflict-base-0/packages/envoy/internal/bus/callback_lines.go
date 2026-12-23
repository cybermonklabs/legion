// The lines a connection's callbacks write, written off nats.go's callback goroutine.

package bus

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// callbackLineBound is how many lines one connection's writer (callbackLines) holds at once, the
// line it is writing among them. Each event of a connection hands over only a few lines: a
// disconnect, a reconnect, at most one failed reconnect attempt per
// natsconn.ReconnectErrorInterval, and an async error for each KV watcher whose consumer misses its
// heartbeats while the connection is down. So a sink that waits seconds on one write (up to 2.8 s
// measured on a loaded builds node) leaves the writer holding far fewer lines than the bound. The
// bound caps what a sink that never returns can pin: 1024 lines of a few attributes each, under a
// megabyte for one connection.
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
	// written, when not nil, is the channel of the close whose line was handed over (handClose).
	// The goroutine closes it once it has written every line it holds.
	written chan struct{}
}

// newCallbackLines is the writer of one connection's callback lines, writing to logger. name is
// the connection's. Each connection has one: the caller of its connect builds it where it builds
// the dial (Dial, startClient, ensureConnWithContext) and passes it to every attempt of that
// connect (connectTrying) and to connectInBackground's callbacks.
func newCallbackLines(logger *slog.Logger, name string) *callbackLines {
	return &callbackLines{logger: logger, name: name}
}

// hand takes a line from a callback and returns at once. The writer's goroutine writes it once it
// has written the lines handed over before it.
func (w *callbackLines) hand(level slog.Level, message string, attrs ...slog.Attr) {
	w.handOver(callbackLine{at: time.Now(), level: level, message: message, attrs: attrs}, nil)
}

// handClose is hand for the line of the connection's close, the last line of its connection. The
// writer closes written once it has written that line and every line handed over before it, so the
// client that keeps written with the close (Client.closeHandled) can wait for the close's lines
// (closeSettled). Where no client keeps it, as for Dial's connections, the writer closes it all
// the same and nothing waits on it.
func (w *callbackLines) handClose(written chan struct{}, level slog.Level, message string, attrs ...slog.Attr) {
	w.handOver(callbackLine{at: time.Now(), level: level, message: message, attrs: attrs}, written)
}

// handOver holds line, or counts it as dropped at the bound, and starts the writer's goroutine when
// it does not run. written, when not nil, is closed once the goroutine has written every line it
// holds.
func (w *callbackLines) handOver(line callbackLine, written chan struct{}) {
	w.mu.Lock()
	if len(w.held) < callbackLineBound {
		w.held = append(w.held, line)
	} else {
		w.dropped++
	}
	if written != nil {
		w.written = written
	}
	start := !w.writing
	w.writing = true
	w.mu.Unlock()
	if start {
		go w.writeHeld()
	}
}

// writeHeld writes the held lines, oldest first, then the WARN of the lines it dropped, if any.
// It returns once it holds no line, and then closes the channel of a close whose line was handed
// over.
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
		written := w.written
		w.held, w.written, w.writing = nil, nil, false
		w.mu.Unlock()
		if written != nil {
			close(written)
		}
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
