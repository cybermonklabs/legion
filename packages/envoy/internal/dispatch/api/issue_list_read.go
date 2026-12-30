package api

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const preferIndexReads = `set_config('random_page_cost', '1.1', true)`

func (s *server) openIssueListRead(ctx context.Context, queue func(batch *pgx.Batch)) (context.Context, *store.ReadSnapshot, error) {
	first := &pgx.Batch{}
	queue(first)
	read, err := s.Deps.Store.Pool.ReadSnapshot(ctx, first)
	if err != nil {
		return ctx, nil, err
	}
	snapshotCtx, _, err := core.SnapshotViewerOf(ctx, read.Tx())
	if err != nil {
		read.Rollback(ctx)
		return ctx, nil, err
	}
	return snapshotCtx, read, nil
}

func sendIssueListRead(ctx context.Context, read *store.ReadSnapshot, batch *pgx.Batch, last bool) error {
	if last {
		return read.Commit(ctx, batch)
	}
	return read.Tx().SendBatch(ctx, batch).Close()
}

func (s *server) readIssuePageByKeys(ctx context.Context, query string, arguments []any, moved bool, beside func(batch *pgx.Batch, keys []string) []string) ([]displaymodel.IssueSummary, error) {
	var keys []string
	ctx, read, err := s.openIssueListRead(ctx, func(batch *pgx.Batch) {
		store.QueueExec(batch, "set the limits of an issue page's transaction", core.PlainReadSettings+", "+preferIndexReads)
		queueIssueKeys(batch, &keys, query, arguments...)
	})
	if err != nil {
		return nil, err
	}
	defer read.Rollback(ctx)
	batch, issues := &pgx.Batch{}, []displaymodel.IssueSummary{}
	if keys = beside(batch, keys); len(keys) > 0 {
		queueIssuesByKey(batch, keys, moved, &issues)
	}
	hides := core.ViewerHidesRows(ctx) && len(keys) > 0
	if err := sendIssueListRead(ctx, read, batch, !hides); err != nil {
		return nil, err
	}
	if hides {
		return issues, issueKeySight{}.hide(ctx, read, issues, true)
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
