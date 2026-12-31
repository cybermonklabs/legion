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
	Sql              string
	Args             []any
	SetupProfileTag  string
	SetupProfileRows int64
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

type setupProfileStatementIndex struct{ counter *StatementCounter }

type setupProfileBatchIndex struct{ counter *StatementCounter }

type setupProfileBatch struct{ next, end int }

func (c *StatementCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.Mu.Lock()
	index := len(c.Sent)
	c.Sent = append(c.Sent, SentStatement{Sql: data.SQL, Args: data.Args})
	c.Mu.Unlock()
	ctx = context.WithValue(ctx, setupProfileStatementIndex{c}, index)
	if hook, ok := ctx.Value(StatementCounterHookKey{}).(func(pgx.TraceQueryStartData)); ok {
		hook(data)
	}
	return ctx
}

func (c *StatementCounter) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if index, ok := ctx.Value(setupProfileStatementIndex{c}).(int); ok {
		c.Mu.Lock()
		c.Sent[index].SetupProfileTag = data.CommandTag.String()
		c.Sent[index].SetupProfileRows = data.CommandTag.RowsAffected()
		c.Mu.Unlock()
	}
}

func (c *StatementCounter) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	c.Mu.Lock()
	first := len(c.Sent)
	for _, queued := range data.Batch.QueuedQueries {
		c.Sent = append(c.Sent, SentStatement{Sql: queued.SQL, Args: queued.Arguments})
	}
	batch := &setupProfileBatch{next: first, end: len(c.Sent)}
	c.Mu.Unlock()
	return context.WithValue(ctx, setupProfileBatchIndex{c}, batch)
}

func (c *StatementCounter) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	batch, ok := ctx.Value(setupProfileBatchIndex{c}).(*setupProfileBatch)
	if !ok {
		return
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	if batch.next < batch.end && c.Sent[batch.next].Sql == data.SQL {
		c.Sent[batch.next].SetupProfileTag = data.CommandTag.String()
		c.Sent[batch.next].SetupProfileRows = data.CommandTag.RowsAffected()
		batch.next++
	}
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
