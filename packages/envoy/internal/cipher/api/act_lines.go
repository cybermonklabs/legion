package api

import (
	"log/slog"
	"sync/atomic"
)

// ActLines writes the log's lines that an operator reads after a restore, OperatorActMessage and SignInRevokedMessage,
// and counts them, so that the operator can see whether one of a copy is missing. A nil one counts nothing.
type ActLines struct{ written atomic.Int64 }

func (l *ActLines) write(message string, fields ...any) {
	slog.Info(message, fields...)
	if l != nil {
		l.written.Add(1)
	}
}

// Written is how many of these lines the copy has written since its start.
func (l *ActLines) Written() int64 {
	if l == nil {
		return 0
	}
	return l.written.Load()
}
