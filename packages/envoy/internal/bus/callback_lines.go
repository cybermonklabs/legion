package bus

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

const callbackLineBound = 1024

const callbackLinesDropped = "envoy nats connection lines dropped at the writer's bound"

type callbackLine struct {
	at      time.Time
	level   slog.Level
	message string
	attrs   []slog.Attr
}

type callbackLines struct {
	logger *slog.Logger
	name   string

	credentialRefusalsUnlogged bool

	mu      sync.Mutex
	held    []callbackLine
	writing bool
	dropped int
	written chan struct{}
}

func newCallbackLines(logger *slog.Logger, name string) *callbackLines {
	return &callbackLines{logger: logger, name: name}
}

func (w *callbackLines) hand(level slog.Level, message string, attrs ...slog.Attr) {
	w.handOver(callbackLine{at: time.Now(), level: level, message: message, attrs: attrs}, nil)
}

func (w *callbackLines) handClose(written chan struct{}, level slog.Level, message string, attrs ...slog.Attr) {
	w.handOver(callbackLine{at: time.Now(), level: level, message: message, attrs: attrs}, written)
}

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
