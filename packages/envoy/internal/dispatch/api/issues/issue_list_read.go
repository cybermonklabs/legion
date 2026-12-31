package issues

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const IssueListRollbackBound = 5 * time.Second

const preferIndexReads = `set_config('random_page_cost', '1.1', true)`

type issueListRead struct {
	conn   *pgxpool.Conn
	tx     pgx.Tx
	ended  bool
	unmark func()
}

func (s *Server) takeIssueListRead(ctx context.Context) (context.Context, *issueListRead, error) {
	conn, err := s.Deps.Store.Pool.Acquire(ctx)
	if err != nil {
		return ctx, nil, err
	}
	ctx, unmark := poolguard.HoldsConnection(ctx)
	return ctx, &issueListRead{conn: conn, unmark: unmark}, nil
}

func (read *issueListRead) begin(ctx context.Context, queue func(batch *pgx.Batch)) error {
	batch := &pgx.Batch{}
	batch.BeginTx(core.ReadOneSnapshot)
	queue(batch)
	results := read.conn.SendBatch(ctx, batch)
	err := results.Close()
	read.tx = results.Tx()
	return err
}

func (read *issueListRead) send(ctx context.Context, batch *pgx.Batch, last bool) error {
	if last {
		store.QueueExec(batch, "end the transaction of an issue listing", "commit")
	}
	if err := read.tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	read.ended = last
	return nil
}

func (read *issueListRead) release(ctx context.Context) {
	if read.tx != nil && !read.ended {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), IssueListRollbackBound)
		defer cancel()
		_ = read.tx.Rollback(rollback)
	}
	read.conn.Release()
	read.unmark()
}

func (s *Server) ReadIssuePageByKeys(ctx context.Context, query string, arguments []any, moved bool, beside func(batch *pgx.Batch, keys []string) []string) ([]displaymodel.IssueSummary, error) {
	ctx, read, err := s.takeIssueListRead(ctx)
	if err != nil {
		return nil, err
	}
	defer read.release(ctx)
	var keys []string
	if err := read.begin(ctx, func(batch *pgx.Batch) {
		store.QueueExec(batch, "set the limits of an issue page's transaction", core.PlainReadSettings+", "+preferIndexReads)
		queueIssueKeys(batch, &keys, query, arguments...)
	}); err != nil {
		return nil, err
	}
	batch, issues := &pgx.Batch{}, []displaymodel.IssueSummary{}
	if keys = beside(batch, keys); len(keys) > 0 {
		queueIssuesByKey(batch, keys, moved, &issues)
	}
	if err := read.send(ctx, batch, true); err != nil {
		return nil, err
	}
	return issues, nil
}

func (s *Server) ReadIssuePage(ctx context.Context, read ListingText, arguments []any, page *IssuePage, moved bool) (issues []displaymodel.IssueSummary, total int, err error) {
	issues, err = s.ReadIssuePageByKeys(ctx, read.page, append(slices.Clone(arguments), page.limit, page.offset), moved, func(batch *pgx.Batch, keys []string) []string {
		if len(keys) < page.limit && (len(keys) > 0 || page.offset == 0) {
			total = page.offset + len(keys)
		} else {
			batch.Queue(read.count, arguments...).QueryRow(func(row pgx.Row) error { return row.Scan(&total) })
		}
		return keys
	})
	return issues, total, err
}
