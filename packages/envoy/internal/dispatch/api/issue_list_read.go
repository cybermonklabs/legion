package api

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const preferIndexReads = `set_config('random_page_cost', '1.1', true)`

func (s *server) readIssuePageByKeys(ctx context.Context, query string, arguments []any, moved bool, beside func(batch *pgx.Batch, keys []string) []string) ([]displaymodel.IssueSummary, error) {
	ctx, read, err := s.deps.Store.Pool.TakeBatchedRead(ctx)
	if err != nil {
		return nil, err
	}
	defer read.Release(ctx)
	var keys []string
	if err := read.Begin(ctx, func(batch *pgx.Batch) {
		store.QueueExec(batch, "set the limits of an issue page's transaction", plainReadSettings+", "+preferIndexReads)
		queueIssueKeys(batch, &keys, query, arguments...)
	}); err != nil {
		return nil, err
	}
	batch, issues := &pgx.Batch{}, []displaymodel.IssueSummary{}
	if keys = beside(batch, keys); len(keys) > 0 {
		queueIssuesByKey(batch, keys, moved, &issues)
	}
	if !viewerHidesRows(ctx) || len(keys) == 0 {
		return issues, read.Send(ctx, batch, true)
	}
	if err := read.Send(ctx, batch, false); err != nil {
		return nil, err
	}
	return issues, issueKeySight{}.hide(ctx, read, issues, true)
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
