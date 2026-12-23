package store

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/noticelog"
)

// TxPool opens a transaction; the daemon's Pool and a raw pgx pool both satisfy it.
type TxPool = pg.BeginPool

func Transact(ctx context.Context, pool TxPool, write func(context.Context, pgx.Tx) error) error {
	return pg.TransactRaw(ctx, pool, pgx.TxOptions{}, write)
}

func TransactWith(ctx context.Context, pool TxPool, options pgx.TxOptions, write func(context.Context, pgx.Tx) error) error {
	return pg.TransactRaw(ctx, pool, options, write)
}

// ReadOnly runs read in a transaction that only reads (pg.ReadOptions): a read-only one of its own,
// or, on a context whose transaction is open, that transaction, which it joins under its own
// options. Its error names what where the transaction, not read, failed.
func ReadOnly[T any](ctx context.Context, pool TxPool, what string, read func(context.Context, pgx.Tx) (T, error)) (T, error) {
	var value, zero T
	var readErr error
	err := pg.TransactRaw(ctx, pool, pg.ReadOptions(ctx), func(ctx context.Context, tx pgx.Tx) error {
		value, readErr = read(ctx, tx)
		return readErr
	})
	switch {
	case err == nil:
		return value, nil
	case readErr == nil:
		return zero, fmt.Errorf("%s: %w", what, err)
	default:
		return zero, err
	}
}

func init() {
	noticelog.Install(logOnCommit)
}

// logOnCommit logs after the transaction commits, or immediately with an error when the
// caller's context has no live commit scope.
func logOnCommit(ctx context.Context, write func(log *slog.Logger)) {
	log := pg.LoggerOf(ctx)
	if pg.CommitScoped(ctx) {
		pg.OnCommit(ctx, func() { write(log) })
		return
	}
	write(log)
	var pcs [6]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	callers := make([]string, 0, len(pcs))
	for len(callers) < len(pcs) {
		frame, more := frames.Next()
		if frame.File != "" {
			callers = append(callers, frame.File+":"+strconv.Itoa(frame.Line))
		}
		if !more {
			break
		}
	}
	log.Error("outbox notice queued outside a commit scope: its line was written at once, before its transaction committed or rolled back",
		"callers", callers)
}
