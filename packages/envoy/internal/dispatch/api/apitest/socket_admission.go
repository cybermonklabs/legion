//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
)

type SentStatement struct {
	Sql  string
	Args []any
}

type StatementCounter struct {
	Mu   sync.Mutex
	Sent []SentStatement
}

func (c *StatementCounter) Record(statements ...SentStatement) {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	c.Sent = append(c.Sent, statements...)
	for _, statement := range statements {
		if IsViewerResolve(statement.Sql) {
			store.DiagTurn("reads the caller")
		}
	}
}

type StatementCounterHookKey struct{}

func (c *StatementCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.Record(SentStatement{Sql: data.SQL, Args: data.Args})
	if hook, ok := ctx.Value(StatementCounterHookKey{}).(func(pgx.TraceQueryStartData)); ok {
		hook(data)
	}
	return ctx
}

func (c *StatementCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type countedBatch struct{ next int }

type countedBatchKey struct{}

// TraceBatchStart records each statement of a batch as sent. The store traces a batch that it encodes
// itself without its arguments, so TraceBatchQuery adds them.
func (c *StatementCounter) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	batch := &countedBatch{next: len(c.Sent)}
	for _, queued := range data.Batch.QueuedQueries {
		c.Sent = append(c.Sent, SentStatement{Sql: queued.SQL, Args: queued.Arguments})
	}
	return context.WithValue(ctx, countedBatchKey{}, batch)
}

func (c *StatementCounter) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	batch, ok := ctx.Value(countedBatchKey{}).(*countedBatch)
	if !ok {
		return
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	if batch.next < len(c.Sent) && c.Sent[batch.next].Sql == data.SQL && c.Sent[batch.next].Args == nil {
		c.Sent[batch.next].Args = data.Args
	}
	batch.next++
}

func (c *StatementCounter) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (c *StatementCounter) Mark() int {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	return len(c.Sent)
}

func (c *StatementCounter) Count(since int, text, first string) int {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	count := 0
	for _, statement := range c.Sent[since:] {
		if strings.Contains(statement.Sql, text) && len(statement.Args) > 0 && fmt.Sprint(statement.Args[0]) == first {
			count++
		}
	}
	return count
}

func (c *StatementCounter) Containing(since int, text string) int {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	count := 0
	for _, statement := range c.Sent[since:] {
		if strings.Contains(statement.Sql, text) {
			count++
		}
	}
	return count
}

func (c *StatementCounter) CountResolves(since int) int {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	count := 0
	for _, statement := range c.Sent[since:] {
		if IsViewerResolve(statement.Sql) {
			count++
		}
	}
	return count
}

const (
	ActorReadText = "from user_sessions where login"
	SignedInLogin = "alice@d.example"
)
