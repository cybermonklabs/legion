package privacy

import (
	"bytes"
	"context"
	"log/slog"
)

// ErrorAttribute preserves the fact that a value is an error before JSON turns it into an
// ordinary string. Even an error accidentally logged under an identifier key is content.
// Apply it before the existing credential-redaction hook in the child's JSON handler.
func ErrorAttribute(_ []string, a slog.Attr) slog.Attr {
	if a.Value.Kind() == slog.KindAny {
		if _, ok := a.Value.Any().(error); ok {
			a.Key = "error"
		}
	}
	return a
}

// ContentHandler is the klog adapter. klog's printf-style calls and ErrorS can carry content in
// msg alone (even with no error attribute), so none of their messages is a daemon constant.
type ContentHandler struct{ slog.Handler }

func (h ContentHandler) Handle(ctx context.Context, r slog.Record) error {
	record := slog.NewRecord(r.Time, r.Level, "klog output", r.PC)
	record.AddAttrs(slog.String("text", r.Message))
	r.Attrs(func(a slog.Attr) bool { record.AddAttrs(a); return true })
	return h.Handler.Handle(ctx, record)
}
func (h ContentHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return ContentHandler{h.Handler.WithAttrs(attrs)}
}
func (h ContentHandler) WithGroup(name string) slog.Handler {
	return ContentHandler{h.Handler.WithGroup(name)}
}

type LogWriter struct{ Log *slog.Logger }

func (w LogWriter) Write(p []byte) (int, error) {
	w.Log.Info("standard log output", "text", string(bytes.TrimSuffix(p, []byte{'\n'})))
	return len(p), nil
}
