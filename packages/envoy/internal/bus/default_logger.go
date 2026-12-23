package bus

import (
	"context"
	"log/slog"
	"slices"
)

var followsDefault = slog.New(defaultHandler{})

type defaultHandler struct {
	steps []func(slog.Handler) slog.Handler
}

func (h defaultHandler) current() slog.Handler {
	handler := slog.Default().Handler()
	for _, step := range h.steps {
		handler = step(handler)
	}
	return handler
}

func (h defaultHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.current().Enabled(ctx, level)
}

// Handle reads the default's handler once and checks the record against that handler: a
// SetDefault between the logger's Enabled and this call would otherwise hand a record to a handler
// that does not take its level.
func (h defaultHandler) Handle(ctx context.Context, record slog.Record) error {
	handler := h.current()
	if !handler.Enabled(ctx, record.Level) {
		return nil
	}
	return handler.Handle(ctx, record)
}

func (h defaultHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return h.then(func(handler slog.Handler) slog.Handler { return handler.WithAttrs(attrs) })
}

func (h defaultHandler) WithGroup(name string) slog.Handler {
	return h.then(func(handler slog.Handler) slog.Handler { return handler.WithGroup(name) })
}

func (h defaultHandler) then(step func(slog.Handler) slog.Handler) defaultHandler {
	return defaultHandler{steps: append(slices.Clip(h.steps), step)}
}
