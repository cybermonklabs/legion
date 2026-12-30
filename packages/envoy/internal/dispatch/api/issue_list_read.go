package api

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const issueListRollbackBound = 5 * time.Second

const preferIndexReads = `set_config('random_page_cost', '1.1', true)`

type issueListRead struct {
	snapshot *store.ReadSnapshot
	tx       pgx.Tx
}

func (s *server) takeIssueListRead(ctx context.Context) (context.Context, *issueListRead, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	snapshot, err := s.Deps.Store.Pool.TakeReadSnapshot(ctx, issueListRollbackBound)
	if err != nil {
		return ctx, nil, err
	}
	return ctx, &issueListRead{snapshot: snapshot}, nil
}

func (read *issueListRead) begin(ctx context.Context, queue func(batch *pgx.Batch)) error {
	batch := &pgx.Batch{}
	queue(batch)
	if err := read.snapshot.Begin(ctx, batch); err != nil {
		return err
	}
	read.tx = read.snapshot.Transaction()
	return nil
}

func (read *issueListRead) send(ctx context.Context, batch *pgx.Batch, last bool) error {
	if last {
		return read.snapshot.Commit(ctx, batch)
	}
	return read.tx.SendBatch(ctx, batch).Close()
}

func (read *issueListRead) release(ctx context.Context) {
	read.snapshot.Release(ctx)
}

func (s *server) readIssuePageByKeys(ctx context.Context, query string, arguments []any, moved bool, beside func(batch *pgx.Batch, keys []string) []string) ([]displaymodel.IssueSummary, error) {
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

func (s *server) readIssuePage(ctx context.Context, read listingText, arguments []any, page *issuePage, moved bool) (issues []displaymodel.IssueSummary, total int, err error) {
	issues, err = s.readIssuePageByKeys(ctx, read.page, append(slices.Clone(arguments), page.limit, page.offset), moved, func(batch *pgx.Batch, keys []string) []string {
		if len(keys) < page.limit && (len(keys) > 0 || page.offset == 0) {
			total = page.offset + len(keys)
		} else {
			batch.Queue(read.count, arguments...).QueryRow(func(row pgx.Row) error { return row.Scan(&total) })
		}
		return keys
	})
	return issues, total, err
}
