//go:build testhooks

package apitest

import (
	"context"
	"fmt"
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
}

type StatementCounterHookKey struct{}

func (c *StatementCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.recordAndHook(ctx, data)
	return ctx
}

func (c *StatementCounter) recordAndHook(ctx context.Context, data pgx.TraceQueryStartData) {
	c.Record(SentStatement{Sql: data.SQL, Args: data.Args})
	if hook, ok := ctx.Value(StatementCounterHookKey{}).(func(pgx.TraceQueryStartData)); ok {
		hook(data)
	}
}

func (c *StatementCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *StatementCounter) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		c.recordAndHook(ctx, pgx.TraceQueryStartData{SQL: queued.SQL, Args: queued.Arguments})
	}
	return ctx
}

func (c *StatementCounter) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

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
