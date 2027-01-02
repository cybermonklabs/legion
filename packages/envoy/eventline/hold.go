//go:build testhooks || envoy_observation_test

package eventline

import (
	"context"
	"log/slog"
)

// HoldWriter queues an entry that holds the process's Log's writer until release is closed: the
// writer writes the entries queued before it and then nothing, as for a standard error that takes
// nothing, while the program's other output goes on. held, where not nil, runs once the writer
// reaches the entry, so a test writes the lines it wants queued behind the hold only after it.
// It is for a program's test build; before Start it does nothing.
func HoldWriter(release <-chan struct{}, held func()) {
	if installed.Load() == nil {
		return
	}
	Hand(holdHandler{release: release, held: held}, slog.Record{})
}

// Held counts the entries that wait behind a hold of the process's Log's writer (HoldWriter), by
// their message. It takes each entry off the queue and puts it back, which keeps their order only
// while the writer is held. It is for a program's test build; before Start it returns nil.
func Held() map[string]int {
	l := installed.Load()
	if l == nil {
		return nil
	}
	l.queueMu.Lock()
	defer l.queueMu.Unlock()
	messages := map[string]int{}
	for range len(l.queue) {
		entry := <-l.queue
		messages[entry.record.Message]++
		l.queue <- entry
	}
	return messages
}

type holdHandler struct {
	release <-chan struct{}
	held    func()
}

func (holdHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h holdHandler) Handle(context.Context, slog.Record) error {
	if h.held != nil {
		h.held()
	}
	<-h.release
	return nil
}

func (h holdHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h holdHandler) WithGroup(string) slog.Handler      { return h }
