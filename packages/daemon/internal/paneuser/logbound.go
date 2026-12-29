package paneuser

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"

	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

const (
	LineKept      = shimwire.MaxAnswerErrorBytes
	LinesRelayed  = 100
	EntriesLogged = 10
)

const (
	CutBytesKey       = "cut_bytes"
	DroppedLinesKey   = "dropped_lines"
	UnnamedEntriesKey = "unnamed_entries"
)

func cutValue(value string) (string, int) {
	return redact.Head(value, LineKept)
}

func CutAttrs(keysAndValues ...string) []any {
	attrs := make([]any, 0, len(keysAndValues)+2)
	cut := 0
	for i := 0; i+1 < len(keysAndValues); i += 2 {
		kept, n := cutValue(keysAndValues[i+1])
		attrs = append(attrs, keysAndValues[i], kept)
		cut += n
	}
	if cut > 0 {
		attrs = append(attrs, CutBytesKey, cut)
	}
	return attrs
}

func CutList(key string, entries []string) []any {
	named := make([]string, 0, min(len(entries), EntriesLogged))
	cut := 0
	for _, entry := range entries[:cap(named)] {
		kept, n := cutValue(entry)
		named, cut = append(named, kept), cut+n
	}
	attrs := []any{key, named}
	if unnamed := len(entries) - len(named); unnamed > 0 {
		attrs = append(attrs, UnnamedEntriesKey, unnamed)
	}
	if cut > 0 {
		attrs = append(attrs, CutBytesKey, cut)
	}
	return attrs
}

func CutText(text string) string {
	return shimwire.CutAnswerError(text)
}

func CutError(text string) error {
	return errors.New(CutText(text))
}

type Lines struct {
	Log     *slog.Logger
	Level   slog.Level
	Message string
	Attrs   []any
}

type Relay struct {
	to Lines

	mu      sync.Mutex
	relayed int
	dropped int
}

func NewRelay(to Lines) *Relay {
	to.Attrs = slices.Clip(to.Attrs)
	return &Relay{to: to}
}

func (r *Relay) Line(text string) {
	if r.to.Log == nil {
		return
	}
	r.mu.Lock()
	if r.relayed == LinesRelayed {
		r.dropped++
		r.mu.Unlock()
		return
	}
	r.relayed++
	r.mu.Unlock()
	kept, cut := cutValue(text)
	attrs := r.to.Attrs
	if cut > 0 {
		attrs = append(attrs, CutBytesKey, cut)
	}
	r.to.Log.Log(context.Background(), r.to.Level, r.to.Message+kept, attrs...)
}

func (r *Relay) End() {
	r.mu.Lock()
	dropped := r.dropped
	r.mu.Unlock()
	if dropped == 0 {
		return
	}
	r.to.Log.Warn(r.to.Message+"the act logged more lines than the daemon relays of one act, and the rest were dropped",
		append(r.to.Attrs, "relayed_lines", LinesRelayed, DroppedLinesKey, dropped)...)
}

type Entries struct {
	Log     *slog.Logger
	Level   slog.Level
	Message string
	Summary string
	Attrs   []any
}

type StepLog struct {
	to      Entries
	named   int
	unnamed int
}

func NewStepLog(to Entries) *StepLog {
	to.Attrs = slices.Clip(to.Attrs)
	return &StepLog{to: to}
}

func (s *StepLog) Line(keysAndValues ...string) {
	if s.named == EntriesLogged {
		s.unnamed++
		return
	}
	s.named++
	if s.to.Log == nil {
		return
	}
	s.to.Log.Log(context.Background(), s.to.Level, s.to.Message, append(CutAttrs(keysAndValues...), s.to.Attrs...)...)
}

func (s *StepLog) End() {
	if s.unnamed == 0 || s.to.Log == nil {
		return
	}
	s.to.Log.Log(context.Background(), s.to.Level, s.to.Summary,
		append(s.to.Attrs, "named_entries", s.named, UnnamedEntriesKey, s.unnamed)...)
}
