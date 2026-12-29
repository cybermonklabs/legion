package store

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
)

const largeArgumentBytes = 64 << 10

const keptArgumentSlots = 64

const argumentReleaseTimeout = time.Second

const largeArgumentsKey = "dispatch.store.largeArguments"

// ClearArguments is the text a tracer sees when a released connection gives back a large statement's
// arguments. PostgreSQL never gets it: in QueryExecModeExec pgx writes a statement's arguments over the
// last ones it kept before it sends anything, so nil arguments ahead of one that does not encode clear
// them on this side. The pool's own mode would prepare the text first.
const ClearArguments = "clear the connection's kept arguments"

var errUnsent = errors.New("store: the argument that keeps ClearArguments from being sent")

type unsentArgument struct{}

func (unsentArgument) Value() (driver.Value, error) { return nil, errUnsent }

type argumentReleaser struct{}

func withArgumentRelease(tracer pgx.QueryTracer) pgx.QueryTracer {
	if tracer == nil {
		return argumentReleaser{}
	}
	return multitracer.New(tracer, argumentReleaser{})
}

func (argumentReleaser) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	markLargeArguments(conn, data.Args)
	return ctx
}

func (argumentReleaser) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (argumentReleaser) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil {
		for _, queued := range data.Batch.QueuedQueries {
			markLargeArguments(conn, queued.Arguments)
		}
	}
	return ctx
}

func (argumentReleaser) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (argumentReleaser) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (argumentReleaser) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	conn := data.Conn
	custom := conn.PgConn().CustomData()
	if _, marked := custom[largeArgumentsKey]; !marked {
		return
	}
	delete(custom, largeArgumentsKey)
	if conn.IsClosed() || conn.PgConn().IsBusy() || conn.PgConn().TxStatus() != 'I' {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), argumentReleaseTimeout)
	defer cancel()
	args := make([]any, 0, keptArgumentSlots+2)
	args = append(args, pgx.QueryExecModeExec)
	args = append(args, make([]any, keptArgumentSlots)...)
	args = append(args, unsentArgument{})
	if _, err := conn.Exec(ctx, ClearArguments, args...); !errors.Is(err, errUnsent) {
		slog.Warn("dispatch: a released connection could not give back a large statement's arguments, so it is closed",
			"error", err)
		_ = conn.Close(ctx)
	}
}

func largeArguments(args []any) bool {
	size := 0
	for _, arg := range args {
		counted, _ := knownArgumentBytes(arg, 0)
		size += counted
	}
	return size > largeArgumentBytes
}

func markLargeArguments(conn *pgx.Conn, args []any) {
	if largeArguments(args) {
		conn.PgConn().CustomData()[largeArgumentsKey] = true
	}
}

func knownArgumentBytes(arg any, elementBytes int) (int, bool) {
	switch value := arg.(type) {
	case string:
		return len(value), true
	case []byte:
		return len(value), true
	case json.RawMessage:
		return len(value), true
	case *string:
		if value == nil {
			return 0, true
		}
		return len(*value), true
	case *[]byte:
		if value == nil {
			return 0, true
		}
		return len(*value), true
	case []string:
		size := 0
		for _, element := range value {
			size += elementBytes + len(element)
		}
		return size, true
	case []*string:
		size := 0
		for _, element := range value {
			size += elementBytes
			if element != nil {
				size += len(*element)
			}
		}
		return size, true
	case [][]byte:
		size := 0
		for _, element := range value {
			size += elementBytes + len(element)
		}
		return size, true
	}
	return 0, false
}
