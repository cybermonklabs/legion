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

type TxPool = pg.BeginPool

func Transact(ctx context.Context, pool TxPool, write func(context.Context, pgx.Tx) error) error {
	return pg.TransactRaw(ctx, pool, pgx.TxOptions{}, write)
}

// TransactWith runs write in a transaction on pool with options. A read-only request on a context
// that carries a read transaction (WithReadTx) runs write in that transaction; any other request
// opens its own.
func TransactWith(ctx context.Context, pool TxPool, options pgx.TxOptions, write func(context.Context, pgx.Tx) error) error {
	if tx, held := ctx.Value(readTxKey{}).(pgx.Tx); held && options == readOnlyOptions {
		return write(ctx, tx)
	}
	return pg.TransactRaw(ctx, pool, options, write)
}

var readOnlyOptions = pgx.TxOptions{AccessMode: pgx.ReadOnly}

type readTxKey struct{}

// WithReadTx returns ctx carrying tx, an open read-only transaction, so that each read-only
// TransactWith or ReadOnly on the returned context reads in tx rather than opening a transaction.
func WithReadTx(ctx context.Context, tx pgx.Tx) context.Context {
	return context.WithValue(ctx, readTxKey{}, tx)
}

func ReadOnly[T any](ctx context.Context, pool TxPool, what string, read func(context.Context, pgx.Tx) (T, error)) (T, error) {
	var value, zero T
	var readErr error
	err := TransactWith(ctx, pool, readOnlyOptions, func(ctx context.Context, tx pgx.Tx) error {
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
