package legionfacts

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// timedStatement is one statement a traced pool ran (timedTracer): its SQL, the arguments it
// bound, when it started and when it ended on the client, the rows it answered (its command tag's
// count, which for a select is the rows it returned), and the error it ended with, nil where it
// ended well. End is the zero time for a statement that has not ended yet.
type timedStatement struct {
	SQL   string
	Args  []any
	Start time.Time
	End   time.Time
	Rows  int64
	Err   error
}

// Took is how long the statement ran, from its start to its end on the client: what a timing of a
// read reads of it.
func (s timedStatement) Took() time.Duration {
	return s.End.Sub(s.Start)
}

// timedTracer keeps every statement run on the pool it traces (storetest.Traced) with its
// arguments and the moments it started and ended, where storetest.StatementRecorder keeps the SQL
// alone: a check of a read's plan explains the statement with the arguments the read bound, and a
// timing of a pass reads each read's time beside them. It is a pgx.QueryTracer, so it sees each
// statement sent on its own, a read's Query among them, and no statement queued in a batch.
type timedTracer struct {
	mu         sync.Mutex
	statements []timedStatement
}

// TraceQueryStart records the statement and the moment it started, and marks its context with its
// place, which pgx hands back to TraceQueryEnd for the same statement.
func (r *timedTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	place := len(r.statements)
	r.statements = append(r.statements, timedStatement{SQL: data.SQL, Args: slices.Clone(data.Args), Start: time.Now()})
	r.mu.Unlock()
	return context.WithValue(ctx, r, place)
}

// TraceQueryEnd records the moment the statement at the place its context carries ended, the rows
// its command tag counts, and its error. The key is the tracer itself, so a context another
// tracer marked names no place here.
func (r *timedTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	place, marked := ctx.Value(r).(int)
	if !marked {
		return
	}
	ended := time.Now()
	r.mu.Lock()
	r.statements[place].End, r.statements[place].Rows, r.statements[place].Err = ended, data.CommandTag.RowsAffected(), data.Err
	r.mu.Unlock()
}

// Statements is every statement r has recorded, in the order they started.
func (r *timedTracer) Statements() []timedStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.statements)
}
