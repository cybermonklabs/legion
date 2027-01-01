package eventline

import (
	"context"
	"io"
	"log/slog"
	"runtime"
	"sync"
)

// InstallForTest installs a Log as Start does, writing to w and with no check that it is the
// process's first, and answers it with the function that installs again the Log installed before
// it and ends this one: its marks stop, and its writer writes what was queued and ends, so that no
// line written after the function returned reaches w. The function waits for that at most
// drainWait; where w takes nothing for longer, the writer ends once w has taken what was queued. A
// second call does nothing. It is eventlinetest's; a program calls Start.
func InstallForTest(program Program, replica string, w io.Writer, opts ...Option) (log *Log, restore func()) {
	l := newLog(program, replica, w, opts)
	previous := installed.Swap(l)
	return l, sync.OnceFunc(func() {
		installed.Store(previous)
		ctx, cancel := context.WithTimeout(context.Background(), drainWait)
		defer cancel()
		l.endMarks(ctx.Done())
		written := make(chan struct{})
		go func() { l.queue <- queued{handler: writerEnd{written: written}} }()
		select {
		case <-written:
		case <-ctx.Done():
		}
	})
}

type writerEnd struct {
	slog.Handler
	written chan struct{}
}

func (e writerEnd) Handle(context.Context, slog.Record) error {
	close(e.written)
	runtime.Goexit()
	return nil
}

// Flush returns once the writer has written every line and record queued before the call. It is
// for a test that reads what the Log wrote, before it ends the Log: once InstallForTest's restore
// has ended the writer, Flush does not return.
func (l *Log) Flush() {
	l.flush(nil)
}
