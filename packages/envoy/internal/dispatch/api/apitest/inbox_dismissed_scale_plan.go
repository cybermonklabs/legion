//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type DismissedScaleSent struct {
	Sql  string
	Args []any
	Rows int64
	Err  error
}

type DismissedScaleTrace struct {
	mu   sync.Mutex
	sent []*DismissedScaleSent
}

type DismissedScaleTraced struct{}

type dismissedScaleSentKey struct{}

func (d *DismissedScaleTrace) Take() []DismissedScaleSent {
	d.mu.Lock()
	defer d.mu.Unlock()
	taken := make([]DismissedScaleSent, 0, len(d.sent))
	for _, sent := range d.sent {
		taken = append(taken, *sent)
	}
	d.sent = nil
	return taken
}

func (d *DismissedScaleTrace) start(ctx context.Context, sql string, args []any) context.Context {
	if ctx.Value(DismissedScaleTraced{}) == nil {
		return ctx
	}
	sent := &DismissedScaleSent{Sql: sql, Args: DismissedScaleArgs(args)}
	d.mu.Lock()
	d.sent = append(d.sent, sent)
	d.mu.Unlock()
	return context.WithValue(ctx, dismissedScaleSentKey{}, sent)
}

func (d *DismissedScaleTrace) End(ctx context.Context, tag pgconn.CommandTag, err error) {
	sent, ok := ctx.Value(dismissedScaleSentKey{}).(*DismissedScaleSent)
	if !ok {
		return
	}
	d.mu.Lock()
	sent.Rows, sent.Err = tag.RowsAffected(), err
	d.mu.Unlock()
}

func (d *DismissedScaleTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return d.start(ctx, data.SQL, data.Args)
}

func (d *DismissedScaleTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	d.End(ctx, data.CommandTag, data.Err)
}

func (d *DismissedScaleTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (d *DismissedScaleTrace) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	d.End(d.start(ctx, data.SQL, data.Args), data.CommandTag, data.Err)
}

func (d *DismissedScaleTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (d *DismissedScaleTrace) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	return d.start(ctx, "copy "+data.TableName.Sanitize()+" from stdin", nil)
}

func (d *DismissedScaleTrace) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromEndData) {
	d.End(ctx, data.CommandTag, data.Err)
}

func DismissedScaleArgs(args []any) []any {
	for len(args) > 0 {
		switch args[0].(type) {
		case pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
			args = args[1:]
			continue
		}
		break
	}
	return args
}

func DismissedScaleLiterals(t *testing.T, connection *pgx.Conn, name string, oids []uint32, args []any) string {
	t.Helper()
	if len(oids) != len(args) {
		t.Fatalf("%s takes %d parameters and was sent %d arguments", name, len(oids), len(args))
	}
	if len(args) == 0 {
		return ""
	}
	types := connection.TypeMap()
	literals := make([]string, 0, len(args))
	for index, argument := range args {
		encoded, err := types.Encode(oids[index], pgx.TextFormatCode, argument, make([]byte, 0, 64))
		if err != nil {
			t.Fatalf("write argument %d of %s (%T) as text: %v", index+1, name, argument, err)
		}
		typeName := "unknown"
		if known, ok := types.TypeForOID(oids[index]); ok {
			typeName = known.Name
		} else {
			t.Fatalf("argument %d of %s has a type (oid %d) this connection does not know", index+1, name, oids[index])
		}
		if encoded == nil {
			literals = append(literals, "null::"+typeName)
			continue
		}
		literals = append(literals, store.QuoteLiteral(string(encoded))+"::"+typeName)
	}
	return "(" + strings.Join(literals, ", ") + ")"
}
