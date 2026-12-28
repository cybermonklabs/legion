package intake

import (
	"context"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

type factLocks struct{ taken atomic.Int64 }

func (l *factLocks) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "legion_take_exclusive(") || strings.Contains(data.SQL, "legion_take_trees(") {
		l.taken.Add(1)
	}
	return ctx
}

func (l *factLocks) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
