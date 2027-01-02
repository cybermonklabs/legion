//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

// failingStatement fails each statement that holds marker, after the first passes of them.
type FailingStatement struct {
	Marker string
	Passes int32
	Asked  atomic.Int32
	Failed atomic.Int32
}

func (f *FailingStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, f.Marker) || f.Asked.Add(1) <= f.Passes {
		return ctx
	}
	f.Failed.Add(1)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	return cancelled
}

func (*FailingStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
